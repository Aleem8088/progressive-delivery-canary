// Command server runs the canary demo HTTP service.
//
// Configuration comes from environment variables (see internal/server). With
// -healthcheck it instead probes a running instance and exits 0 or 1, which
// lets a distroless image (no shell, no curl) define a Docker HEALTHCHECK.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Aleem8088/progressive-delivery-canary/app/internal/server"
)

// version is overridden at build time with -ldflags "-X main.version=...".
var version = "dev"

const shutdownTimeout = 15 * time.Second

func main() {
	os.Exit(run())
}

func run() int {
	healthcheck := flag.Bool("healthcheck", false, "probe the local /healthz endpoint and exit")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	cfg, err := server.ConfigFromEnv(os.Getenv, version)
	if err != nil {
		logger.Error("invalid configuration", "err", err)
		return 2
	}

	if *healthcheck {
		return probe(server.HealthcheckURL(cfg.Addr))
	}

	s := server.New(cfg, server.WithLogger(logger))
	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()

	logger.Info("starting",
		"addr", cfg.Addr,
		"version", cfg.Version,
		"error_rate", cfg.ErrorRate,
		"extra_latency", cfg.ExtraLatency.String(),
	)
	s.SetReady(true)

	select {
	case err := <-errCh:
		logger.Error("server stopped unexpectedly", "err", err)
		return 1
	case <-ctx.Done():
	}

	// Fail readiness first so the endpoints controller removes this pod
	// before the listener closes; otherwise in-flight traffic sees resets.
	s.SetReady(false)
	logger.Info("draining", "delay", cfg.DrainDelay.String())
	time.Sleep(cfg.DrainDelay)

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("graceful shutdown failed", "err", err)
		return 1
	}
	if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("server error", "err", err)
		return 1
	}
	logger.Info("stopped")
	return 0
}

func probe(url string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		return 1
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		return 1
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "healthcheck: status", resp.StatusCode)
		return 1
	}
	return 0
}
