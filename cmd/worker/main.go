// Command worker delivers webhooks in the background. It polls Postgres for due
// deliveries, atomically claims a batch (internal/dispatch), and POSTs each to
// its endpoint behind an SSRF guard with retry/backoff (internal/delivery), all
// under a bounded worker pool. It also serves a liveness probe so Kubernetes can
// restart it, and drains in-flight deliveries on SIGTERM/SIGINT.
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
	"github.com/c0dem4sters/relay/internal/delivery"
	"github.com/c0dem4sters/relay/internal/dispatch"
	"github.com/c0dem4sters/relay/internal/httpapi"
	"github.com/c0dem4sters/relay/internal/observability"
	"github.com/c0dem4sters/relay/internal/store/postgres"
)

const (
	// shutdownTimeout bounds how long we wait for the health server to drain.
	shutdownTimeout = 10 * time.Second
	// dbConnectTimeout bounds the initial connectivity check against Postgres.
	dbConnectTimeout = 10 * time.Second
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
	wcfg, err := config.LoadWorkerConfig()
	if err != nil {
		return fmt.Errorf("load worker config: %w", err)
	}

	logger := observability.NewLogger(cfg.LogLevel)

	if cfg.DatabaseURL == "" {
		return fmt.Errorf("RELAY_DATABASE_URL is required for the worker binary")
	}

	// Open the pool and verify connectivity up front so a misconfigured DSN fails
	// the process at boot rather than on the first claim.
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

	// Hand-wired dependency injection, mirroring cmd/api: the Postgres delivery
	// adapter implements the claim and process ports the worker stages depend on.
	deliveries := postgres.NewDeliveryRepo(pool)
	claimer := dispatch.NewClaimer(deliveries, wcfg.ClaimBatch, wcfg.Lease)

	// SSRF policy: block private/loopback/link-local by default; only a local
	// test opt-in (AllowPrivateTargets) permits them.
	policy := delivery.BlockPrivate
	if wcfg.AllowPrivateTargets {
		policy = delivery.AllowAll
		logger.Warn("SSRF guard disabled: worker may dial private/loopback addresses (RELAY_ALLOW_PRIVATE_TARGETS)")
	}
	sender := delivery.NewSender(wcfg.DeliveryTimeout, policy)
	backoff := delivery.Backoff{Base: wcfg.BackoffBase, Factor: wcfg.BackoffFactor, Cap: wcfg.BackoffCap}
	processor := delivery.NewProcessor(deliveries, sender, backoff, wcfg.MaxAttempts, config.LeaseMargin, logger)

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

	healthErrCh := make(chan error, 1)
	go func() {
		logger.Info("worker health server starting", "addr", cfg.WorkerAddr)
		if err := healthSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			healthErrCh <- err
		}
	}()

	loopDone := make(chan error, 1)
	go func() {
		loopDone <- delivery.RunLoop(ctx, claimer, processor, delivery.LoopOptions{
			PollInterval: wcfg.PollInterval,
			Concurrency:  wcfg.Concurrency,
			DrainTimeout: wcfg.DrainTimeout,
		}, logger)
	}()

	logger.Info("worker started",
		"poll_interval", wcfg.PollInterval.String(),
		"claim_batch", wcfg.ClaimBatch,
		"concurrency", wcfg.Concurrency,
		"lease", wcfg.Lease.String(),
		"max_attempts", wcfg.MaxAttempts,
	)

	// Wait for either a shutdown signal or a fatal health-server failure. On a
	// health-server failure, cancel the loop (via stop) so it drains before exit.
	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	case err := <-healthErrCh:
		stop()
		<-loopDone
		return fmt.Errorf("health server: %w", err)
	}

	// Let the delivery loop finish draining before tearing down the health server.
	if err := <-loopDone; err != nil {
		return fmt.Errorf("delivery loop: %w", err)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	err = healthSrv.Shutdown(shutdownCtx)
	cancel()
	if err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}

	logger.Info("worker stopped")
	return nil
}
