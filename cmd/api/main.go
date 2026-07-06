// Command api is the relay HTTP ingress: it accepts events and endpoint CRUD
// from clients over a versioned REST API guarded by per-tenant API keys, and
// persists them to Postgres.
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

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/c0dem4sters/relay/internal/config"
	"github.com/c0dem4sters/relay/internal/httpapi"
	"github.com/c0dem4sters/relay/internal/ingest"
	"github.com/c0dem4sters/relay/internal/observability"
	"github.com/c0dem4sters/relay/internal/store/postgres"
)

const (
	// shutdownTimeout bounds how long we wait for in-flight requests to drain.
	shutdownTimeout = 10 * time.Second
	// dbConnectTimeout bounds the initial connectivity check against Postgres.
	dbConnectTimeout = 10 * time.Second
)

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

	if cfg.DatabaseURL == "" {
		return fmt.Errorf("RELAY_DATABASE_URL is required for the api binary")
	}

	// Open the pool and verify connectivity up front so a misconfigured DSN fails
	// the process at boot rather than on the first request.
	pool, err := pgxpool.New(context.Background(), cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("create pgx pool: %w", err)
	}
	defer pool.Close()

	pingCtx, cancelPing := context.WithTimeout(context.Background(), dbConnectTimeout)
	err = pool.Ping(pingCtx)
	cancelPing()
	if err != nil {
		return fmt.Errorf("ping database: %w", err)
	}
	logger.Info("connected to database")

	// Hand-wired dependency injection: concrete Postgres adapters implement the
	// domain ports the HTTP layer and ingest service depend on.
	apiKeys := postgres.NewAPIKeyRepo(pool)
	endpoints := postgres.NewEndpointRepo(pool)
	messages := postgres.NewMessageRepo(pool)
	deliveries := postgres.NewDeliveryRepo(pool)
	ingestSvc := ingest.NewService(messages, endpoints, deliveries)

	srv := &http.Server{
		Addr: cfg.APIAddr,
		Handler: httpapi.NewRouter(httpapi.Deps{
			Logger:     logger,
			APIKeys:    apiKeys,
			Endpoints:  endpoints,
			Messages:   messages,
			Deliveries: deliveries,
			Ingest:     ingestSvc,
		}),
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
