package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"hatchery/internal/api"
	"hatchery/internal/docker"
	"hatchery/internal/servers"
	"hatchery/internal/store"
)

//go:embed web
var assets embed.FS

func defaultDBPath() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".local", "share", "hatchery", "hatchery.db")
	}
	return "hatchery.db"
}

func main() {
	dbPath := flag.String("db", defaultDBPath(), "SQLite database file path")
	listenAddr := flag.String("listen", ":8080", "HTTP listen address")
	flag.Parse()

	st, err := store.New(*dbPath)
	if err != nil {
		log.Fatalf("init store: %v", err)
	}
	defer st.Close()

	d, err := docker.New(os.Getuid(), os.Getgid())
	if err != nil {
		log.Fatalf("init docker client: %v", err)
	}

	mgr := servers.New(st, d)
	mgr.StartWatcher(context.Background())
	a := api.New(mgr, st, d)

	mux := http.NewServeMux()
	a.Routes(mux)

	webFS, err := fs.Sub(assets, "web")
	if err != nil {
		log.Fatalf("embed web fs: %v", err)
	}
	mux.Handle("/", http.FileServerFS(webFS))

	srv := &http.Server{
		Addr:              *listenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		// No WriteTimeout so large uploads, SSE, and long-lived console WebSockets are not cut off.
	}
	log.Printf("hatchery listening on %s (db: %s)", *listenAddr, *dbPath)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("http server: %v", err)
	}
}
