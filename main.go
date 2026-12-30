package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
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
	resetAuth := flag.Bool("reset-auth", false, "Clear admin user and sessions, then exit")
	flag.Parse()

	st, err := store.New(*dbPath)
	if err != nil {
		log.Fatalf("init store: %v", err)
	}
	defer st.Close()

	if *resetAuth {
		if err := st.ResetAuth(); err != nil {
			log.Fatalf("reset auth: %v", err)
		}
		log.Printf("cleared admin account and sessions in %s", *dbPath)
		return
	}

	d, err := docker.New(os.Getuid(), os.Getgid())
	if err != nil {
		log.Fatalf("init docker client: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	mgr := servers.New(st, d)
	mgr.StartWatcher(ctx)
	mgr.AutoStartAll(ctx)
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
		Handler:           a.RequireAuth(mux),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		// No WriteTimeout so large uploads, SSE, and long-lived console WebSockets are not cut off.
	}
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("http shutdown: %v", err)
		}
	}()

	log.Printf("hatchery listening on %s (db: %s)", *listenAddr, *dbPath)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("http server: %v", err)
	}
	stop()
	<-shutdownDone
}
