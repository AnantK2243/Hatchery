package api

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"

	"hatchery/internal/files"
)

func (a *API) serverDir(w http.ResponseWriter, r *http.Request) (string, bool) {
	srv, err := a.st.Get(r.PathValue("id"))
	if err != nil {
		handleErr(w, err)
		return "", false
	}
	return srv.Dir, true
}

func handleFileErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, files.ErrInvalidPath):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, files.ErrTooLarge):
		writeErr(w, http.StatusRequestEntityTooLarge, err.Error())
	case errors.Is(err, os.ErrNotExist):
		writeErr(w, http.StatusNotFound, err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, err.Error())
	}
}

func (a *API) listFiles(w http.ResponseWriter, r *http.Request) {
	root, ok := a.serverDir(w, r)
	if !ok {
		return
	}
	entries, err := files.List(root, r.URL.Query().Get("path"))
	if err != nil {
		handleFileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, entries)
}

func (a *API) readFile(w http.ResponseWriter, r *http.Request) {
	root, ok := a.serverDir(w, r)
	if !ok {
		return
	}
	data, err := files.Read(root, r.URL.Query().Get("path"))
	if err != nil {
		handleFileErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (a *API) writeFile(w http.ResponseWriter, r *http.Request) {
	root, ok := a.serverDir(w, r)
	if !ok {
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := files.Write(root, r.URL.Query().Get("path"), data); err != nil {
		handleFileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *API) uploadFile(w http.ResponseWriter, r *http.Request) {
	root, ok := a.serverDir(w, r)
	if !ok {
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid multipart request: "+err.Error())
		return
	}

	relDir := r.URL.Query().Get("path")
	var uploaded []string
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, "failed reading multipart stream: "+err.Error())
			return
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		rawName := part.FileName()
		if _, params, err := mime.ParseMediaType(part.Header.Get("Content-Disposition")); err == nil && params["filename"] != "" {
			rawName = params["filename"]
		}
		name, err := files.SaveUpload(root, relDir, rawName, part)
		_ = part.Close()
		if err != nil {
			handleFileErr(w, err)
			return
		}
		uploaded = append(uploaded, name)
	}
	if len(uploaded) == 0 {
		writeErr(w, http.StatusBadRequest, "no file part found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"files": uploaded,
	})
}

func (a *API) unzipFile(w http.ResponseWriter, r *http.Request) {
	root, ok := a.serverDir(w, r)
	if !ok {
		return
	}
	count, err := files.Unzip(root, r.URL.Query().Get("path"))
	if err != nil {
		handleFileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"extracted": count,
	})
}

func (a *API) downloadFile(w http.ResponseWriter, r *http.Request) {
	root, ok := a.serverDir(w, r)
	if !ok {
		return
	}
	target, err := files.SafePath(root, r.URL.Query().Get("path"))
	if err != nil {
		handleFileErr(w, err)
		return
	}
	info, err := os.Stat(target)
	if err != nil {
		handleFileErr(w, err)
		return
	}
	if info.IsDir() {
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(target)+".zip"))
		_ = files.ZipDir(w, target)
		return
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(target)))
	http.ServeFile(w, r, target)
}

func (a *API) deleteFile(w http.ResponseWriter, r *http.Request) {
	root, ok := a.serverDir(w, r)
	if !ok {
		return
	}
	if err := files.Delete(root, r.URL.Query().Get("path")); err != nil {
		handleFileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
