package docker

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/events"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
	"github.com/docker/docker/errdefs"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/docker/go-connections/nat"
)

// Network is the shared Docker bridge network used by managed containers.
const Network = "hatchery"

// Name returns the Docker container name for a server ID.
func Name(id string) string {
	return "hatchery-" + id
}

func installName(id string) string {
	return "hatchery-install-" + id
}

// Client is a thin wrapper around the Docker Engine SDK.
type Client struct {
	cli          *client.Client
	uid          int
	gid          int
	gamesVolume  string // Docker named volume mounted at /srv/games, if running in Docker
	hostGamesDir string // Host bind-mount path for /srv/games, if running in Docker
}

// StartSpec describes the container configuration for starting a server.
type StartSpec struct {
	ID       string
	Image    string
	Dir      string
	MemoryMB int
	Ports    []int
	Env      []string
}

// New creates a Docker SDK client configured from environment variables.
// uid and gid specify the user/group that game containers run as.
func New(uid, gid int) (*Client, error) {
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, err
	}
	if uid <= 0 {
		uid = 1000
	}
	if gid <= 0 {
		gid = 1000
	}
	c := &Client{cli: cli, uid: uid, gid: gid}
	c.detectSelfGamesMount()
	return c, nil
}

// detectSelfGamesMount inspects our own container (when running in Docker) so sibling
// game containers automatically inherit the same named volume or host bind mount for /srv/games.
func (c *Client) detectSelfGamesMount() {
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	info, err := c.cli.ContainerInspect(ctx, hostname)
	if err != nil {
		return
	}
	for _, m := range info.Mounts {
		if filepath.Clean(m.Destination) != "/srv/games" {
			continue
		}
		if m.Type == mount.TypeVolume && m.Name != "" {
			c.gamesVolume = m.Name
		} else if m.Type == mount.TypeBind && m.Source != "" {
			c.hostGamesDir = filepath.Clean(m.Source)
		}
		return
	}
}

// serverMount builds the Docker mount for a server's /srv/games/<id> directory.
func (c *Client) serverMount(localDir, target string) mount.Mount {
	if rel, err := filepath.Rel("/srv/games", localDir); err == nil && !strings.HasPrefix(rel, "..") {
		if c.gamesVolume != "" {
			return mount.Mount{
				Type:          mount.TypeVolume,
				Source:        c.gamesVolume,
				Target:        target,
				VolumeOptions: &mount.VolumeOptions{Subpath: rel},
			}
		}
		if c.hostGamesDir != "" {
			return mount.Mount{
				Type:   mount.TypeBind,
				Source: filepath.Join(c.hostGamesDir, rel),
				Target: target,
			}
		}
	}
	return mount.Mount{Type: mount.TypeBind, Source: localDir, Target: target}
}

// HasImage reports whether img is already present in the local Docker image cache.
func (c *Client) HasImage(ctx context.Context, img string) bool {
	_, _, err := c.cli.ImageInspectWithRaw(ctx, img)
	return err == nil
}

// EnsureNetwork ensures the shared bridge network exists.
func (c *Client) EnsureNetwork(ctx context.Context) error {
	_, err := c.cli.NetworkInspect(ctx, Network, network.InspectOptions{})
	if err == nil {
		return nil
	}
	if !client.IsErrNotFound(err) {
		return err
	}
	_, err = c.cli.NetworkCreate(ctx, Network, network.CreateOptions{
		Driver: "bridge",
	})
	if errdefs.IsConflict(err) {
		return nil
	}
	return err
}

// Pull downloads an image and drains the response stream.
func (c *Client) Pull(ctx context.Context, img string) error {
	rc, err := c.cli.ImagePull(ctx, img, image.PullOptions{})
	if err != nil {
		return err
	}
	defer rc.Close()
	_, err = io.Copy(io.Discard, rc)
	return err
}

// RunInstall executes an egg installation script inside a throwaway container,
// streaming demuxed output to log, then fixes file ownership to the panel uid:gid.
func (c *Client) RunInstall(ctx context.Context, id, img, entrypoint, script, dir string, env []string, log io.Writer) (int, error) {
	cname := installName(id)
	_ = c.cli.ContainerRemove(ctx, cname, container.RemoveOptions{Force: true})

	_ = os.MkdirAll(dir, 0o755)
	scriptPath := filepath.Join(dir, ".hatchery-install.sh")
	normalized := strings.ReplaceAll(script, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "")
	if err := os.WriteFile(scriptPath, []byte(normalized), 0o755); err != nil {
		return -1, fmt.Errorf("write install script: %w", err)
	}
	defer os.Remove(scriptPath)

	if strings.TrimSpace(entrypoint) == "" {
		entrypoint = "bash"
	}

	wrapper := fmt.Sprintf(`"$1" /mnt/server/.hatchery-install.sh; rc=$?; chown -R %d:%d /mnt/server; exit $rc`, c.uid, c.gid)
	cfg := &container.Config{
		Image:      img,
		Entrypoint: []string{},
		Cmd:        []string{"sh", "-c", wrapper, "_", entrypoint},
		Tty:        false,
		WorkingDir: "/mnt/server",
		Env:        env,
		Labels:     map[string]string{"hatchery.id": id, "hatchery.install": "true"},
	}
	hostCfg := &container.HostConfig{
		Mounts: []mount.Mount{c.serverMount(dir, "/mnt/server")},
	}

	resp, err := c.cli.ContainerCreate(ctx, cfg, hostCfg, nil, nil, cname)
	if err != nil {
		return -1, fmt.Errorf("create install container: %w", err)
	}
	defer func() {
		_ = c.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true})
	}()

	if err := c.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return -1, fmt.Errorf("start install container: %w", err)
	}

	logDone := make(chan error, 1)
	logReader, err := c.cli.ContainerLogs(ctx, resp.ID, container.LogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Follow:     true,
	})
	if err != nil {
		return -1, fmt.Errorf("attach install logs: %w", err)
	}
	go func() {
		defer logReader.Close()
		_, copyErr := stdcopy.StdCopy(log, log, logReader)
		logDone <- copyErr
	}()

	waitCh, errCh := c.cli.ContainerWait(ctx, resp.ID, container.WaitConditionNotRunning)
	var exitCode int
	select {
	case err := <-errCh:
		if err != nil {
			<-logDone
			return -1, fmt.Errorf("wait install container: %w", err)
		}
	case waitResp := <-waitCh:
		exitCode = int(waitResp.StatusCode)
		if waitResp.Error != nil && waitResp.Error.Message != "" {
			<-logDone
			return exitCode, fmt.Errorf("install wait error: %s", waitResp.Error.Message)
		}
	}
	<-logDone
	return exitCode, nil
}

// Start removes any prior container for s.ID and creates/starts a fresh one.
func (c *Client) Start(ctx context.Context, s StartSpec) error {
	if err := c.Remove(ctx, s.ID); err != nil {
		return err
	}

	exposed := nat.PortSet{}
	bindings := nat.PortMap{}
	for _, p := range s.Ports {
		portStr := strconv.Itoa(p)
		for _, proto := range []string{"tcp", "udp"} {
			np, err := nat.NewPort(proto, portStr)
			if err != nil {
				return fmt.Errorf("invalid port %d/%s: %w", p, proto, err)
			}
			exposed[np] = struct{}{}
			bindings[np] = []nat.PortBinding{{HostIP: "0.0.0.0", HostPort: portStr}}
		}
	}

	var resources container.Resources
	if s.MemoryMB > 0 {
		resources.Memory = int64(s.MemoryMB) << 20
	}

	cfg := &container.Config{
		Image:        s.Image,
		Env:          s.Env,
		Tty:          true,
		OpenStdin:    true,
		AttachStdin:  true,
		StdinOnce:    false,
		WorkingDir:   "/home/container",
		User:         fmt.Sprintf("%d:%d", c.uid, c.gid),
		Labels:       map[string]string{"hatchery.id": s.ID},
		ExposedPorts: exposed,
	}
	hostCfg := &container.HostConfig{
		Mounts:       []mount.Mount{c.serverMount(s.Dir, "/home/container")},
		Resources:    resources,
		NetworkMode:  container.NetworkMode(Network),
		PortBindings: bindings,
	}

	_ = os.MkdirAll(s.Dir, 0o755)
	if os.Getuid() == 0 {
		_ = os.Lchown(s.Dir, c.uid, c.gid)
	}
	resp, err := c.cli.ContainerCreate(ctx, cfg, hostCfg, nil, nil, Name(s.ID))
	if err != nil {
		return fmt.Errorf("create container: %w", err)
	}
	if err := c.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return fmt.Errorf("start container: %w", err)
	}
	return nil
}

func isStoppedState(state string) bool {
	return state == "missing" || state == "exited" || state == "dead" || state == "created"
}

// Stop sends stopCmd to stdin (or SIGINT if "^C"), waits up to timeout, then falls back to ContainerStop.
func (c *Client) Stop(ctx context.Context, id, stopCmd string, timeout time.Duration) error {
	cname := Name(id)
	state, err := c.Inspect(ctx, id)
	if err != nil || isStoppedState(state) {
		return err
	}

	if strings.TrimSpace(stopCmd) == "^C" {
		if err := c.cli.ContainerKill(ctx, cname, "SIGINT"); err != nil && !client.IsErrNotFound(err) {
			return err
		}
	} else if strings.TrimSpace(stopCmd) != "" {
		if stdin, err := c.Attach(ctx, id); err == nil {
			_, _ = io.WriteString(stdin, stopCmd+"\n")
			_ = stdin.Close()
		}
	}

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	waitCh, errCh := c.cli.ContainerWait(waitCtx, cname, container.WaitConditionNotRunning)
	select {
	case <-waitCh:
		return nil
	case err := <-errCh:
		if err == nil || client.IsErrNotFound(err) {
			return nil
		}
		// Fallback to ContainerStop if waiting timed out or failed.
	}

	secs := 5
	err = c.cli.ContainerStop(ctx, cname, container.StopOptions{Timeout: &secs})
	if client.IsErrNotFound(err) {
		return nil
	}
	return err
}

// Kill immediately force-stops a server container with SIGKILL and waits for it to exit.
func (c *Client) Kill(ctx context.Context, id string) error {
	cname := Name(id)
	state, err := c.Inspect(ctx, id)
	if err != nil || isStoppedState(state) {
		return err
	}
	if err := c.cli.ContainerKill(ctx, cname, "SIGKILL"); err != nil {
		if client.IsErrNotFound(err) || errdefs.IsConflict(err) {
			return nil
		}
		return err
	}
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	waitCh, errCh := c.cli.ContainerWait(waitCtx, cname, container.WaitConditionNotRunning)
	select {
	case <-waitCh:
		return nil
	case err := <-errCh:
		if err == nil || client.IsErrNotFound(err) {
			return nil
		}
		return err
	}
}

// Remove force-removes a server container, ignoring not-found errors.
func (c *Client) Remove(ctx context.Context, id string) error {
	err := c.cli.ContainerRemove(ctx, Name(id), container.RemoveOptions{Force: true})
	if err != nil && !client.IsErrNotFound(err) {
		return err
	}
	return nil
}

// Inspect returns the container's live state (e.g. "running", "exited", "missing").
func (c *Client) Inspect(ctx context.Context, id string) (string, error) {
	info, err := c.cli.ContainerInspect(ctx, Name(id))
	if err != nil {
		if client.IsErrNotFound(err) {
			return "missing", nil
		}
		return "", err
	}
	if info.State != nil {
		return info.State.Status, nil
	}
	return "unknown", nil
}

// Logs follows raw TTY output (stdout+stderr merged) from a server container.
// If since is non-empty, streams all logs from that RFC3339Nano timestamp onward.
func (c *Client) Logs(ctx context.Context, id, since string) (io.ReadCloser, error) {
	opts := container.LogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Follow:     true,
		Tail:       "200",
		Since:      since,
	}
	if since != "" {
		opts.Tail = "all"
	}
	return c.cli.ContainerLogs(ctx, Name(id), opts)
}

// LogPage holds a chunk of historical container logs and cursors for pagination.
type LogPage struct {
	Raw     string `json:"raw"`
	Oldest  string `json:"oldest"`
	Newest  string `json:"newest"`
	HasMore bool   `json:"has_more"`
}

// MaxLogLimit is the maximum number of log lines returned per LogsPage call.
const MaxLogLimit = 2000

// LogsPage returns up to limit lines strictly before the given RFC3339Nano timestamp
// (or the latest limit lines when before is empty), with timestamps stripped from Raw.
func (c *Client) LogsPage(ctx context.Context, id, before string, limit int) (LogPage, error) {
	if limit <= 0 {
		limit = 200
	}
	if limit > MaxLogLimit {
		limit = MaxLogLimit
	}
	tail := strconv.Itoa(limit + 1)
	if before != "" {
		// Docker applies Tail before Until, so older pages must scan with Tail="all".
		tail = "all"
	}
	rc, err := c.cli.ContainerLogs(ctx, Name(id), container.LogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Follow:     false,
		Timestamps: true,
		Until:      before,
		Tail:       tail,
	})
	if err != nil {
		if client.IsErrNotFound(err) {
			return LogPage{}, nil
		}
		return LogPage{}, err
	}
	defer rc.Close()

	type lineItem struct {
		ts   time.Time
		text string
	}
	// Keep only the last limit+1 lines in memory while streaming.
	capSize := limit + 1
	ring := make([]lineItem, capSize)
	total := 0
	reader := bufio.NewReaderSize(rc, 64*1024)
	for {
		line, readErr := reader.ReadString('\n')
		if len(line) > 0 {
			ts, body := splitDockerTimestamp(line)
			ring[total%capSize] = lineItem{ts: ts, text: body}
			total++
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return LogPage{}, readErr
		}
	}

	var page LogPage
	if total == 0 {
		return page, nil
	}
	count := total
	if total > limit {
		page.HasMore = true
		count = limit
	}
	start := total - count

	var sb strings.Builder
	for i := start; i < total; i++ {
		it := ring[i%capSize]
		sb.WriteString(it.text)
		if !it.ts.IsZero() {
			if page.Oldest == "" {
				page.Oldest = it.ts.Add(-time.Nanosecond).UTC().Format(time.RFC3339Nano)
			}
			page.Newest = it.ts.Add(time.Nanosecond).UTC().Format(time.RFC3339Nano)
		}
	}
	page.Raw = sb.String()
	return page, nil
}

func splitDockerTimestamp(line string) (time.Time, string) {
	idx := strings.IndexByte(line, ' ')
	if idx <= 0 {
		return time.Time{}, line
	}
	ts, err := time.Parse(time.RFC3339Nano, line[:idx])
	if err != nil {
		return time.Time{}, line
	}
	return ts, line[idx+1:]
}

type hijackWriter struct {
	types.HijackedResponse
}

func (h *hijackWriter) Write(p []byte) (int, error) {
	return h.Conn.Write(p)
}

func (h *hijackWriter) Close() error {
	h.HijackedResponse.Close()
	return nil
}

// Attach opens a writable stdin stream to a running container.
func (c *Client) Attach(ctx context.Context, id string) (io.WriteCloser, error) {
	resp, err := c.cli.ContainerAttach(ctx, Name(id), container.AttachOptions{
		Stream: true,
		Stdin:  true,
	})
	if err != nil {
		return nil, err
	}
	return &hijackWriter{HijackedResponse: resp}, nil
}

// Event describes a container lifecycle status change emitted by Docker.
type Event struct {
	ServerID string
	Status   string
}

// WatchEvents subscribes to Docker container events for Hatchery-managed containers
// and invokes onEvent on each status transition until ctx is cancelled.
// If onReconnect is non-nil, it is called after each reconnect to re-seed status.
func (c *Client) WatchEvents(ctx context.Context, onEvent func(Event), onReconnect func()) {
	f := filters.NewArgs(
		filters.Arg("type", "container"),
		filters.Arg("label", "hatchery.id"),
	)
	first := true
	for {
		msgCh, errCh := c.cli.Events(ctx, events.ListOptions{Filters: f})
		if !first && onReconnect != nil {
			onReconnect()
		}
		first = false
		reconnect := false
		for !reconnect {
			select {
			case <-ctx.Done():
				return
			case <-errCh:
				if ctx.Err() != nil {
					return
				}
				reconnect = true
			case msg, ok := <-msgCh:
				if !ok {
					reconnect = true
					break
				}
				if msg.Actor.Attributes["hatchery.install"] == "true" {
					continue
				}
				id := msg.Actor.Attributes["hatchery.id"]
				if id == "" {
					continue
				}
				if status, mapped := mapEventAction(string(msg.Action)); mapped {
					onEvent(Event{ServerID: id, Status: status})
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

func mapEventAction(action string) (string, bool) {
	switch action {
	case "start", "unpause":
		return "running", true
	case "die", "stop":
		return "exited", true
	case "pause":
		return "paused", true
	case "restart":
		return "restarting", true
	case "create":
		return "created", true
	case "destroy":
		return "missing", true
	default:
		return "", false
	}
}
