// Command server runs the Proposal Checker HTTP server: the JSON API, the
// static web client, the retention job and a separate metrics listener.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ls1intum/proposal-checker/server/internal/api"
	"github.com/ls1intum/proposal-checker/server/internal/auth"
	"github.com/ls1intum/proposal-checker/server/internal/config"
	"github.com/ls1intum/proposal-checker/server/internal/db"
	"github.com/ls1intum/proposal-checker/server/internal/limits"
	"github.com/ls1intum/proposal-checker/server/internal/llm"
	"github.com/ls1intum/proposal-checker/server/internal/retention"
	"github.com/ls1intum/proposal-checker/server/internal/sessions"
	"github.com/ls1intum/proposal-checker/server/internal/uploads"
)

// version is set at build time (-ldflags "-X main.version=...").
var version = "dev"

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})).With("version", version))
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck())
	}
	if err := run(); err != nil {
		slog.Error("server stopped", "error", err.Error())
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if cfg.DevMode && !auth.DevLoginCompiled {
		return errors.New("AUTH_DEV_MODE=true needs a binary built with the devlogin tag; release images do not have it")
	}
	if cfg.DatabaseURL == "" {
		return errors.New("DATABASE_URL is required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	d, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Migrate(ctx); err != nil {
		return err
	}
	if cfg.DevMode {
		users := make([]db.DevUser, 0, len(auth.DevUsers))
		for _, u := range auth.DevUsers {
			users = append(users, u)
		}
		if err := d.SeedDevUsers(ctx, users); err != nil {
			return err
		}
		slog.Warn("dev login mode is enabled; do not use this in production")
	}
	authSvc, err := auth.NewService(cfg, d)
	if err != nil {
		return err
	}
	up, err := uploads.New(cfg.UploadDir)
	if err != nil {
		return err
	}
	bg, cancelBG := context.WithCancel(context.Background())
	defer cancelBG()
	store := sessions.New(bg)
	srv := &api.Server{
		Cfg: cfg, DB: d, Auth: authSvc, Sessions: store, Uploads: up,
		ReviewLimit: limits.NewSliding(cfg.RateLimitMax, cfg.RateLimitWindow),
		ShareLimit:  limits.NewSliding(5, 15*time.Minute),
		Access:      api.NewProviderAccess(d),
		HTTPClient:  &http.Client{Timeout: llm.RequestTimeout},
		Env:         llm.Env(cfg.Env),
		BG:          bg,
	}
	go func() {
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-bg.Done():
				return
			case <-t.C:
				srv.ReviewLimit.Cleanup()
				srv.ShareLimit.Cleanup()
			}
		}
	}()
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			select {
			case <-bg.Done():
				return
			case <-t.C:
				up.Cleanup()
			}
		}
	}()
	(&retention.Job{DB: d, Uploads: up, Days: cfg.RetentionDays, Active: store.Active}).Start(bg)

	httpSrv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           srv.Router(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	var metricsSrv *http.Server
	if cfg.MetricsToken != "" {
		metricsSrv = &http.Server{Addr: ":" + cfg.MetricsPort, Handler: api.MetricsHandler(cfg.MetricsToken), ReadHeaderTimeout: 10 * time.Second}
		go func() {
			if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				slog.Error("metrics listener failed", "error", err.Error())
			}
		}()
	} else {
		slog.Warn("METRICS_TOKEN is not set; the metrics listener is disabled")
	}
	errCh := make(chan error, 1)
	go func() {
		slog.Info("listening", "port", cfg.Port, "metrics_port", cfg.MetricsPort)
		errCh <- httpSrv.ListenAndServe()
	}()
	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
	}
	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	if metricsSrv != nil {
		_ = metricsSrv.Shutdown(shutdownCtx)
	}
	cancelBG()
	done := make(chan struct{})
	go func() { srv.Wait(); close(done) }()
	select {
	case <-done:
	case <-shutdownCtx.Done():
	}
	return nil
}

// healthcheck probes /api/health on the local port (used by the Docker
// HEALTHCHECK, because the runtime image has no curl).
func healthcheck() int {
	port := os.Getenv("PORT")
	if port == "" {
		port = "3000"
	}
	client := &http.Client{Timeout: 4 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + port + "/api/health")
	if err != nil {
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}
