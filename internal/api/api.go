package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hatchery/internal/docker"
	"hatchery/internal/egg"
	"hatchery/internal/servers"
	"hatchery/internal/store"
)

const maxEggSize = 2 << 20 // 2 MB

// API serves Hatchery's HTTP REST and WebSocket endpoints.
type API struct {
	m        *servers.Manager
	st       *store.Store
	d        *docker.Client
	loginSem chan struct{}
}

// New creates an API handler set.
func New(m *servers.Manager, st *store.Store, d *docker.Client) *API {
	return &API{m: m, st: st, d: d, loginSem: make(chan struct{}, 2)}
}

// Routes registers all API routes on mux using Go 1.22 ServeMux patterns.
func (a *API) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/auth/status", a.authStatus)
	mux.HandleFunc("POST /api/auth/setup", a.authSetup)
	mux.HandleFunc("POST /api/auth/login", a.authLogin)
	mux.HandleFunc("POST /api/auth/logout", a.authLogout)

	mux.HandleFunc("GET /api/eggs", a.listEggs)
	mux.HandleFunc("POST /api/eggs", a.uploadEgg)
	mux.HandleFunc("GET /api/eggs/{id}", a.getEgg)
	mux.HandleFunc("PUT /api/eggs/{id}", a.updateEgg)
	mux.HandleFunc("DELETE /api/eggs/{id}", a.deleteEgg)
	mux.HandleFunc("POST /api/eggs/{id}/autofill", a.autoFillEgg)
	mux.HandleFunc("GET /api/events", a.eventsSSE)

	mux.HandleFunc("GET /api/servers", a.listServers)
	mux.HandleFunc("POST /api/servers", a.createServer)
	mux.HandleFunc("GET /api/servers/{id}", a.getServer)
	mux.HandleFunc("PUT /api/servers/{id}", a.updateServer)
	mux.HandleFunc("DELETE /api/servers/{id}", a.deleteServer)
	mux.HandleFunc("POST /api/servers/{id}/start", a.startServer)
	mux.HandleFunc("POST /api/servers/{id}/stop", a.stopServer)
	mux.HandleFunc("POST /api/servers/{id}/kill", a.killServer)
	mux.HandleFunc("POST /api/servers/{id}/restart", a.restartServer)
	mux.HandleFunc("POST /api/servers/{id}/reinstall", a.reinstallServer)
	mux.HandleFunc("GET /api/servers/{id}/install-log", a.getInstallLog)
	mux.HandleFunc("GET /api/servers/{id}/logs", a.getServerLogs)
	mux.HandleFunc("GET /api/servers/{id}/console", a.consoleWS)

	mux.HandleFunc("GET /api/servers/{id}/files", a.listFiles)
	mux.HandleFunc("DELETE /api/servers/{id}/files", a.deleteFile)
	mux.HandleFunc("GET /api/servers/{id}/files/content", a.readFile)
	mux.HandleFunc("POST /api/servers/{id}/files/content", a.writeFile)
	mux.HandleFunc("POST /api/servers/{id}/files/upload", a.uploadFile)
	mux.HandleFunc("POST /api/servers/{id}/files/unzip", a.unzipFile)
	mux.HandleFunc("GET /api/servers/{id}/files/download", a.downloadFile)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func handleErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, err.Error())
	case errors.Is(err, servers.ErrValidation):
		writeErr(w, http.StatusBadRequest, err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, err.Error())
	}
}

func (a *API) listEggs(w http.ResponseWriter, r *http.Request) {
	raws, err := a.st.ListEggs()
	if err != nil {
		handleErr(w, err)
		return
	}
	eggs := make([]egg.Egg, 0, len(raws))
	for _, raw := range raws {
		e, err := egg.Parse(raw.ID, raw.Raw)
		if err != nil {
			handleErr(w, err)
			return
		}
		eggs = append(eggs, e)
	}
	writeJSON(w, http.StatusOK, eggs)
}

func readLimited(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeErr(w, http.StatusRequestEntityTooLarge, "request body too large")
			return nil, false
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return nil, false
	}
	return data, true
}

func (a *API) uploadEgg(w http.ResponseWriter, r *http.Request) {
	var (
		filename string
		data     []byte
	)
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, maxEggSize+64*1024)
		f, hdr, err := r.FormFile("file")
		if err != nil {
			writeErr(w, http.StatusBadRequest, "missing \"file\" form field")
			return
		}
		defer f.Close()
		filename = hdr.Filename
		data, err = io.ReadAll(io.LimitReader(f, maxEggSize+1))
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if len(data) > maxEggSize {
			writeErr(w, http.StatusRequestEntityTooLarge, "egg exceeds 2 MB limit")
			return
		}
	} else {
		filename = r.URL.Query().Get("name")
		var ok bool
		if data, ok = readLimited(w, r, maxEggSize); !ok {
			return
		}
	}
	saved, err := egg.ValidateAndSlug(filename, data)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := a.st.SaveEgg(saved.ID, data); err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, saved)
}

func (a *API) getEgg(w http.ResponseWriter, r *http.Request) {
	raw, err := a.st.GetEgg(r.PathValue("id"))
	if err != nil {
		handleErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (a *API) updateEgg(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	data, ok := readLimited(w, r, maxEggSize)
	if !ok {
		return
	}
	parsed, err := egg.ValidateAndSlug(id, data)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := a.st.SaveEgg(id, data); err != nil {
		handleErr(w, err)
		return
	}
	parsed.ID = id
	writeJSON(w, http.StatusOK, parsed)
}

func (a *API) deleteEgg(w http.ResponseWriter, r *http.Request) {
	if err := a.st.DeleteEgg(r.PathValue("id")); err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *API) autoFillEgg(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	raw, err := a.st.GetEgg(id)
	if err != nil {
		handleErr(w, err)
		return
	}
	eg, err := egg.Parse(id, raw)
	if err != nil {
		handleErr(w, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var body struct {
		Input string `json:"input"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	res, err := eg.RunAutoFill(r.Context(), body.Input)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *API) listServers(w http.ResponseWriter, r *http.Request) {
	views, err := a.m.List(r.Context())
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, views)
}

func (a *API) createServer(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req servers.CreateReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	srv, err := a.m.Create(r.Context(), req)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, srv)
}

func (a *API) getServer(w http.ResponseWriter, r *http.Request) {
	view, err := a.m.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *API) updateServer(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req servers.UpdateReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	srv, err := a.m.Update(r.Context(), r.PathValue("id"), req)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, srv)
}

func (a *API) deleteServer(w http.ResponseWriter, r *http.Request) {
	if err := a.m.Delete(r.Context(), r.PathValue("id"), r.URL.Query().Get("files") == "true"); err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *API) startServer(w http.ResponseWriter, r *http.Request) {
	if err := a.m.Start(r.Context(), r.PathValue("id")); err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *API) stopServer(w http.ResponseWriter, r *http.Request) {
	if err := a.m.Stop(r.Context(), r.PathValue("id")); err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *API) killServer(w http.ResponseWriter, r *http.Request) {
	if err := a.m.Kill(r.Context(), r.PathValue("id")); err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *API) restartServer(w http.ResponseWriter, r *http.Request) {
	if err := a.m.Restart(r.Context(), r.PathValue("id")); err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *API) reinstallServer(w http.ResponseWriter, r *http.Request) {
	if err := a.m.Reinstall(r.Context(), r.PathValue("id")); err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *API) getInstallLog(w http.ResponseWriter, r *http.Request) {
	content, err := a.st.GetInstallLog(r.PathValue("id"))
	if err != nil {
		handleErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, content)
}

func (a *API) getServerLogs(w http.ResponseWriter, r *http.Request) {
	limit := 200
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 {
		limit = min(n, docker.MaxLogLimit)
	}
	page, err := a.d.LogsPage(r.Context(), r.PathValue("id"), r.URL.Query().Get("before"), limit)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (a *API) eventsSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch, unsub := a.m.Subscribe()
	defer unsub()

	_, _ = io.WriteString(w, ": connected\n\n")
	flusher.Flush()

	keepalive := time.NewTicker(30 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			_, _ = io.WriteString(w, ": ping\n\n")
			flusher.Flush()
		case ev := <-ch:
			data, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		}
	}
}
