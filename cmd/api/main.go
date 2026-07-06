// Command api is the relay HTTP ingress: it accepts events and endpoint CRUD
// from clients. In this MVP skeleton it only serves the liveness probe; the
// business routes are wired in later tasks.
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

// shutdownTimeout bounds how long we wait for in-flight requests to drain.
const shutdownTimeout = 10 * time.Second

func main() {
	if err := run(); err != nil {
		// The structured logger may not exist yet (e.g. config failed to load),
		// so fall back to the default slog logger for this last-resort message.
		slog.Error("api exited with error", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	logger := observability.NewLogger(cfg.LogLevel)

	srv := &http.Server{
		Addr:              cfg.APIAddr,
		Handler:           httpapi.NewRouter(logger),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Cancel ctx on SIGINT/SIGTERM to trigger graceful shutdown.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// ListenAndServe blocks; surface a real bind/serve failure over errCh.
	errCh := make(chan error, 1)
	go func() {
		logger.Info("api starting", "addr", cfg.APIAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	case err := <-errCh:
		return fmt.Errorf("http server: %w", err)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	logger.Info("api shutting down", "timeout", shutdownTimeout.String())
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}

	logger.Info("api stopped")
	return nil
}
