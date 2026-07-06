// Command worker delivers webhooks in the background. In this MVP skeleton it
// only serves a liveness probe (so Kubernetes can restart it) and runs a
// placeholder heartbeat loop. The real delivery loop — claim due deliveries
// (internal/dispatch) and POST them to endpoints (internal/delivery) — lands in
// Task 4.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/c0dem4sters/relay/internal/config"
	"github.com/c0dem4sters/relay/internal/httpapi"
	"github.com/c0dem4sters/relay/internal/observability"
)

const (
	// shutdownTimeout bounds how long we wait for the health server to drain.
	shutdownTimeout = 10 * time.Second
	// heartbeatInterval is how often the placeholder loop logs it is alive.
	heartbeatInterval = 10 * time.Second
)

func main() {
	if err := run(); err != nil {
		slog.Error("worker exited with error", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	logger := observability.NewLogger(cfg.LogLevel)

	// Workers are not part of the client-facing API, so they expose only a
	// liveness probe on their own port for orchestration health checks.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", httpapi.HealthHandler)
	healthSrv := &http.Server{
		Addr:              cfg.WorkerAddr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		logger.Info("worker health server starting", "addr", cfg.WorkerAddr)
		if err := healthSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()

	logger.Info("worker started", "note", "placeholder delivery loop (Task 4)")

	for {
		select {
		case <-ctx.Done():
			logger.Info("shutdown signal received")

			shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
			err := healthSrv.Shutdown(shutdownCtx)
			cancel()
			if err != nil {
				return fmt.Errorf("graceful shutdown: %w", err)
			}

			logger.Info("worker stopped")
			return nil

		case err := <-errCh:
			return fmt.Errorf("health server: %w", err)

		case <-ticker.C:
			// Placeholder for the delivery loop coming in Task 4:
			// claim due deliveries and POST them to their endpoints.
			logger.Info("worker heartbeat", "status", "idle")
		}
	}
}
