package main

import (
	"context"
	"encoding/json"
	"github.com/Dimassta/log-inspector/internal/config"
	"github.com/Dimassta/log-inspector/internal/httpapi"
	"github.com/Dimassta/log-inspector/internal/storage"
	"github.com/Dimassta/log-inspector/internal/worker"
	"log/slog"
	"net/http"
	_ "net/http/pprof"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	if err := run(); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}
func run() error {
	c, err := config.Load()
	if err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: c.LogLevel})).With("env", c.Env)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err = os.MkdirAll(c.UploadDir, 0750); err != nil {
		return err
	}
	db, err := storage.Open(ctx, c.DatabaseURL, storage.PoolOptions{MaxOpenConns: c.DBMaxOpenConns, MaxIdleConns: c.DBMaxIdleConns, ConnMaxLifetime: c.DBConnMaxLife}, log)
	if err != nil {
		return err
	}
	defer db.Close()
	store := storage.New(db, c.DBQueryTimeout)
	// Только одна реплика владеет очередью.
	if _, err = store.FailUnfinished(ctx, "обработка прервана перезапуском"); err != nil {
		return err
	}
	pool := worker.New(store, worker.Options{Workers: c.Workers, PollInterval: c.PollInterval, JobDelay: c.JobDelay, MaxLineBytes: c.MaxLineBytes}, log)
	done := make(chan struct{})
	go func() { defer close(done); pool.Run(ctx) }()
	api := httpapi.New(store, pool, c.UploadDir, c.MaxUploadBytes, log)
	server := &http.Server{Addr: c.HTTPAddr, Handler: api.Routes(), ReadHeaderTimeout: 5 * time.Second}
	errs := make(chan error, 2)
	if c.DiagAddr != "" {
		http.HandleFunc("GET /stats", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(db.Stats())
		})
		diag := &http.Server{Addr: c.DiagAddr, ReadHeaderTimeout: 5 * time.Second}
		defer diag.Close()
		go func() { errs <- diag.ListenAndServe() }()
	}
	go func() { errs <- server.ListenAndServe() }()
	select {
	case err = <-errs:
		stop()
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), c.ShutdownTimeout)
	defer cancel()
	if e := server.Shutdown(shutdown); e != nil {
		return e
	}
	select {
	case <-done:
		return err
	case <-shutdown.Done():
		return shutdown.Err()
	}
}
