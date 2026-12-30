package servers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"hatchery/internal/docker"
	"hatchery/internal/egg"
	"hatchery/internal/store"
)

// ErrValidation marks user-input validation errors (mapped to HTTP 400).
var ErrValidation = errors.New("validation error")

var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// GamesDir is the root directory where all server files live.
const GamesDir = "/srv/games"

const stopTimeout = 30 * time.Second

// StatusEvent is pushed to SSE subscribers when a server's Docker status or install state changes.
type StatusEvent struct {
	ID      string `json:"id"`
	Status  string `json:"status,omitempty"`
	State   string `json:"state,omitempty"`
	Deleted bool   `json:"deleted,omitempty"`
}

// Manager orchestrates server lifecycle across store, eggs, and Docker.
type Manager struct {
	st *store.Store
	d  *docker.Client

	mu       sync.RWMutex
	statuses map[string]string
	subs     map[chan StatusEvent]struct{}
}

// CreateReq is the payload for creating a new server.
type CreateReq struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Egg       string            `json:"egg"`
	Image     string            `json:"image"`
	MemoryMB  int               `json:"memory_mb"`
	Ports     []int             `json:"ports"`
	AutoStart bool              `json:"auto_start"`
	Vars      map[string]string `json:"vars"`
}

// UpdateReq is the payload for updating editable server settings.
type UpdateReq struct {
	Name      string            `json:"name"`
	Image     string            `json:"image"`
	MemoryMB  int               `json:"memory_mb"`
	Ports     []int             `json:"ports"`
	Startup   string            `json:"startup"`
	StopCmd   string            `json:"stop_cmd"`
	AutoStart bool              `json:"auto_start"`
	Vars      map[string]string `json:"vars"`
}

// View combines a persisted manifest with live Docker container status.
type View struct {
	store.Server
	Status string `json:"status"`
}

// New constructs a Manager.
func New(st *store.Store, d *docker.Client) *Manager {
	return &Manager{
		st:       st,
		d:        d,
		statuses: make(map[string]string),
		subs:     make(map[chan StatusEvent]struct{}),
	}
}

// StartWatcher seeds the in-memory container status map once, then listens to Docker events.
func (m *Manager) StartWatcher(ctx context.Context) {
	if list, err := m.st.List(); err == nil {
		for _, srv := range list {
			if st, err := m.d.Inspect(ctx, srv.ID); err == nil {
				m.mu.Lock()
				m.statuses[srv.ID] = st
				m.mu.Unlock()
			}
		}
	}
	go m.d.WatchEvents(ctx, func(ev docker.Event) {
		m.mu.Lock()
		m.statuses[ev.ServerID] = ev.Status
		m.mu.Unlock()

		var state string
		if srv, err := m.st.Get(ev.ServerID); err == nil {
			state = srv.State
		}
		m.broadcast(StatusEvent{ID: ev.ServerID, Status: ev.Status, State: state})
	})
}

// AutoStartAll starts all installed servers marked with auto_start in the background.
func (m *Manager) AutoStartAll(ctx context.Context) {
	list, err := m.st.List()
	if err != nil {
		log.Printf("autostart: list servers: %v", err)
		return
	}
	for _, srv := range list {
		if !srv.AutoStart || srv.State != "installed" {
			continue
		}
		go func(id string) {
			if err := m.Start(ctx, id); err != nil {
				log.Printf("autostart %s: %v", id, err)
			}
		}(srv.ID)
	}
}

// Subscribe registers a channel for live StatusEvents and returns an unsubscribe function.
func (m *Manager) Subscribe() (<-chan StatusEvent, func()) {
	ch := make(chan StatusEvent, 16)
	m.mu.Lock()
	m.subs[ch] = struct{}{}
	m.mu.Unlock()
	return ch, func() {
		m.mu.Lock()
		delete(m.subs, ch)
		m.mu.Unlock()
	}
}

func (m *Manager) broadcast(ev StatusEvent) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for ch := range m.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (m *Manager) statusOf(ctx context.Context, id string) string {
	m.mu.RLock()
	st, ok := m.statuses[id]
	m.mu.RUnlock()
	if ok {
		return st
	}
	state, err := m.d.Inspect(ctx, id)
	if err != nil {
		log.Printf("inspect %s: %v", id, err)
		return "unknown"
	}
	m.mu.Lock()
	m.statuses[id] = state
	m.mu.Unlock()
	return state
}

func validationErr(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrValidation}, args...)...)
}

// Create validates req and persists a new server manifest in not_installed state.
func (m *Manager) Create(ctx context.Context, req CreateReq) (store.Server, error) {
	id := strings.TrimSpace(req.ID)
	if !idRe.MatchString(id) {
		return store.Server{}, validationErr("id must match %s", idRe.String())
	}
	if _, err := m.st.Get(id); err == nil {
		return store.Server{}, validationErr("server %q already exists", id)
	} else if !errors.Is(err, store.ErrNotFound) {
		return store.Server{}, err
	}

	dir := filepath.Join(GamesDir, id)

	rawEgg, err := m.st.GetEgg(req.Egg)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.Server{}, validationErr("egg %q not found", req.Egg)
		}
		return store.Server{}, err
	}
	eg, err := egg.Parse(req.Egg, rawEgg)
	if err != nil {
		return store.Server{}, err
	}

	img := strings.TrimSpace(req.Image)
	if img == "" {
		img = firstDockerImage(eg.DockerImages)
	}

	vars := make(map[string]string, len(eg.Variables)+len(req.Vars))
	for _, v := range eg.Variables {
		vars[v.EnvVariable] = v.DefaultValue
	}
	for k, v := range req.Vars {
		vars[k] = v
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return store.Server{}, fmt.Errorf("create server dir: %w", err)
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = id
	}

	srv := store.Server{
		ID:        id,
		Name:      name,
		Egg:       eg.ID,
		Image:     img,
		Dir:       dir,
		MemoryMB:  req.MemoryMB,
		Ports:     req.Ports,
		Vars:      vars,
		Startup:   eg.Startup,
		StopCmd:   eg.Config.Stop,
		AutoStart: req.AutoStart,
		State:     "not_installed",
		CreatedAt: time.Now().UTC(),
	}
	if err := m.st.Save(srv); err != nil {
		return store.Server{}, err
	}
	_ = m.d.Remove(ctx, srv.ID)
	m.mu.Lock()
	m.statuses[srv.ID] = "missing"
	m.mu.Unlock()
	m.broadcast(StatusEvent{ID: srv.ID, Status: "missing", State: srv.State})

	return srv, nil
}

// Update modifies editable settings on an existing server manifest.
// Changes apply on the next Start/Restart (or Reinstall for install variables).
func (m *Manager) Update(ctx context.Context, id string, req UpdateReq) (store.Server, error) {
	srv, err := m.st.Get(id)
	if err != nil {
		return store.Server{}, err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = srv.ID
	}

	srv.Name = name
	srv.Image = strings.TrimSpace(req.Image)
	srv.MemoryMB = req.MemoryMB
	srv.Ports = req.Ports
	srv.Startup = req.Startup
	srv.StopCmd = req.StopCmd
	srv.AutoStart = req.AutoStart
	srv.Vars = req.Vars

	if err := m.st.Save(srv); err != nil {
		return store.Server{}, err
	}
	return srv, nil
}

// Reinstall resets a server's state to installing and re-runs its egg install script in the background.
func (m *Manager) Reinstall(ctx context.Context, id string) error {
	srv, err := m.st.Get(id)
	if err != nil {
		return err
	}
	_ = m.d.Stop(ctx, id, srv.StopCmd, stopTimeout)
	_ = m.d.Remove(ctx, id)
	srv.State = "installing"
	if err := m.st.Save(srv); err != nil {
		return err
	}
	m.broadcast(StatusEvent{ID: srv.ID, Status: m.statusOf(ctx, srv.ID), State: srv.State})
	go m.install(srv.ID)
	return nil
}

func (m *Manager) install(id string) {
	ctx := context.Background()
	if err := m.st.ResetInstallLog(id); err != nil {
		log.Printf("install %s: reset log: %v", id, err)
		m.setState(id, "install_failed")
		return
	}
	logWriter := m.st.NewInstallLogWriter(id)

	writeLine := func(format string, args ...any) {
		_, _ = fmt.Fprintf(logWriter, "[hatchery] "+format+"\n", args...)
	}

	srv, err := m.st.Get(id)
	if err != nil {
		writeLine("failed to load server manifest: %v", err)
		return
	}

	rawEgg, err := m.st.GetEgg(srv.Egg)
	if err != nil {
		writeLine("failed to load egg %q: %v", srv.Egg, err)
		m.setState(id, "install_failed")
		return
	}
	eg, err := egg.Parse(srv.Egg, rawEgg)
	if err != nil {
		writeLine("failed to parse egg %q: %v", srv.Egg, err)
		m.setState(id, "install_failed")
		return
	}

	inst := eg.Scripts.Installation
	if strings.TrimSpace(inst.Script) == "" {
		writeLine("egg %q has no install script; marking as installed.", eg.ID)
	} else {
		if strings.TrimSpace(inst.Container) == "" {
			writeLine("egg %q install script has no container image", eg.ID)
			m.setState(id, "install_failed")
			return
		}

		writeLine("pulling install image %s...", inst.Container)
		if err := m.d.Pull(ctx, inst.Container); err != nil {
			writeLine("failed to pull install image: %v", err)
			m.setState(id, "install_failed")
			return
		}

		writeLine("running install script in %s...", srv.Dir)
		env := egg.Env(buildVars(srv))
		exitCode, err := m.d.RunInstall(ctx, srv.ID, inst.Container, inst.Entrypoint, inst.Script, srv.Dir, env, logWriter)
		if err != nil {
			writeLine("install error: %v", err)
			m.setState(id, "install_failed")
			return
		}
		if exitCode != 0 {
			writeLine("install script exited with code %d", exitCode)
			m.setState(id, "install_failed")
			return
		}
	}

	if eg.HasFeature("eula") {
		if err := os.WriteFile(filepath.Join(srv.Dir, "eula.txt"), []byte("eula=true\n"), 0o644); err != nil {
			writeLine("warning: failed to write eula.txt: %v", err)
		} else {
			writeLine("wrote eula.txt (eula=true).")
		}
	}

	writeLine("installation completed successfully.")
	m.setState(id, "installed")
}

func (m *Manager) setState(id, state string) {
	srv, err := m.st.Get(id)
	if err != nil {
		log.Printf("setState %s: %v", id, err)
		return
	}
	srv.State = state
	if err := m.st.Save(srv); err != nil {
		log.Printf("setState save %s: %v", id, err)
		return
	}
	m.mu.RLock()
	st := m.statuses[id]
	m.mu.RUnlock()
	if st == "" {
		st = "missing"
	}
	m.broadcast(StatusEvent{ID: id, Status: st, State: state})
}

// Start recreates and starts the Docker container for an installed server.
func (m *Manager) Start(ctx context.Context, id string) error {
	srv, err := m.st.Get(id)
	if err != nil {
		return err
	}
	if srv.State != "installed" {
		return validationErr("server %q is not installed (state: %s)", id, srv.State)
	}
	if st, err := m.d.Inspect(ctx, id); err == nil && st == "running" {
		return nil
	}
	if err := m.d.EnsureNetwork(ctx); err != nil {
		return fmt.Errorf("ensure docker network: %w", err)
	}
	if err := m.d.Pull(ctx, srv.Image); err != nil {
		log.Printf("start %s: pull %s failed (continuing with local image if present): %v", id, srv.Image, err)
	}

	vars := buildVars(srv)
	if rawEgg, err := m.st.GetEgg(srv.Egg); err == nil {
		if eg, err := egg.Parse(srv.Egg, rawEgg); err == nil && len(eg.Config.Files) > 0 {
			if err := egg.ApplyConfigFiles(srv.Dir, eg.Config.Files, vars); err != nil {
				log.Printf("start %s: %v", id, err)
			}
		}
	}

	spec := docker.StartSpec{
		ID:       srv.ID,
		Image:    srv.Image,
		Dir:      srv.Dir,
		MemoryMB: srv.MemoryMB,
		Ports:    srv.Ports,
		Env:      egg.Env(vars),
	}
	return m.d.Start(ctx, spec)
}

// Stop gracefully stops the server container.
func (m *Manager) Stop(ctx context.Context, id string) error {
	srv, err := m.st.Get(id)
	if err != nil {
		return err
	}
	return m.d.Stop(ctx, srv.ID, srv.StopCmd, stopTimeout)
}

// Kill immediately force-stops the server container with SIGKILL.
func (m *Manager) Kill(ctx context.Context, id string) error {
	srv, err := m.st.Get(id)
	if err != nil {
		return err
	}
	return m.d.Kill(ctx, srv.ID)
}

// Restart stops then starts the server container.
func (m *Manager) Restart(ctx context.Context, id string) error {
	if err := m.Stop(ctx, id); err != nil {
		return err
	}
	return m.Start(ctx, id)
}

// Delete stops and removes the server container, manifest, and install log.
// When deleteFiles is true, srv.Dir is also removed from disk.
func (m *Manager) Delete(ctx context.Context, id string, deleteFiles bool) error {
	srv, err := m.st.Get(id)
	if err != nil {
		return err
	}
	_ = m.d.Stop(ctx, srv.ID, srv.StopCmd, stopTimeout)
	_ = m.d.Remove(ctx, srv.ID)
	if deleteFiles && srv.Dir != "" && filepath.Clean(srv.Dir) != "/" {
		if err := os.RemoveAll(srv.Dir); err != nil {
			return fmt.Errorf("delete server files: %w", err)
		}
	}
	if err := m.st.Delete(srv.ID); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.statuses, srv.ID)
	m.mu.Unlock()
	m.broadcast(StatusEvent{ID: srv.ID, Deleted: true})
	return nil
}

// List returns all servers paired with their cached live Docker status.
func (m *Manager) List(ctx context.Context) ([]View, error) {
	list, err := m.st.List()
	if err != nil {
		return nil, err
	}
	views := make([]View, 0, len(list))
	for _, srv := range list {
		views = append(views, View{Server: srv, Status: m.statusOf(ctx, srv.ID)})
	}
	return views, nil
}

// Get returns a single server paired with its cached live Docker status.
func (m *Manager) Get(ctx context.Context, id string) (View, error) {
	srv, err := m.st.Get(id)
	if err != nil {
		return View{}, err
	}
	return View{Server: srv, Status: m.statusOf(ctx, srv.ID)}, nil
}

// buildVars merges user variables with built-in SERVER_* and rendered STARTUP values.
func buildVars(srv store.Server) map[string]string {
	vars := make(map[string]string, len(srv.Vars)+4)
	for k, v := range srv.Vars {
		vars[k] = v
	}
	vars["SERVER_MEMORY"] = strconv.Itoa(srv.MemoryMB)
	vars["SERVER_IP"] = "0.0.0.0"

	port := 25565
	if len(srv.Ports) > 0 {
		port = srv.Ports[0]
	}
	vars["SERVER_PORT"] = strconv.Itoa(port)
	vars["STARTUP"] = egg.Render(srv.Startup, vars)
	return vars
}

func firstDockerImage(images map[string]string) string {
	if len(images) == 0 {
		return ""
	}
	labels := make([]string, 0, len(images))
	for k := range images {
		labels = append(labels, k)
	}
	sort.Strings(labels)
	return images[labels[0]]
}
