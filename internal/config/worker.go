package config

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

// Worker-specific environment variable names. Like the shared ones, all are
// prefixed with RELAY_ so the three binaries share one namespace.
const (
	envWorkerPollInterval  = "RELAY_WORKER_POLL_INTERVAL"
	envWorkerClaimBatch    = "RELAY_WORKER_CLAIM_BATCH"
	envWorkerConcurrency   = "RELAY_WORKER_CONCURRENCY"
	envWorkerLease         = "RELAY_WORKER_LEASE"
	envWorkerDrainTimeout  = "RELAY_WORKER_DRAIN_TIMEOUT"
	envDeliveryTimeout     = "RELAY_DELIVERY_TIMEOUT"
	envDeliveryMaxAttempts = "RELAY_DELIVERY_MAX_ATTEMPTS"
	envBackoffBase         = "RELAY_BACKOFF_BASE"
	envBackoffFactor       = "RELAY_BACKOFF_FACTOR"
	envBackoffCap          = "RELAY_BACKOFF_CAP"
	envAllowPrivateTargets = "RELAY_ALLOW_PRIVATE_TARGETS"
)

// Worker-config defaults. These are the sane production values; tests construct
// their own tiny values directly rather than via the environment.
const (
	defaultWorkerPollInterval = 1 * time.Second
	// Default claim batch equals default concurrency: claim no more than one wave
	// of deliveries can be processed at once within a single lease, so no claimed
	// item waits behind others long enough to blow its deadline.
	defaultWorkerClaimBatch    = 8
	defaultWorkerConcurrency   = 8
	defaultWorkerLease         = 30 * time.Second
	defaultWorkerDrainTimeout  = 25 * time.Second
	defaultDeliveryTimeout     = 10 * time.Second
	defaultDeliveryMaxAttempts = 8
	defaultBackoffBase         = 2 * time.Second
	defaultBackoffFactor       = 2.0
	defaultBackoffCap          = 5 * time.Minute
	defaultAllowPrivateTargets = false
)

// LeaseMargin is the safety buffer between when a worker must stop processing a
// claimed delivery and when its lease actually expires. The lease must be at
// least ceil(ClaimBatch/Concurrency)*DeliveryTimeout + LeaseMargin so that, after
// every wave of the batch has had a full-timeout HTTP attempt, there is still room
// for the terminal DB write to land before another worker could reclaim (and
// re-token) the row. The processor also derives a per-attempt deadline of
// (next_attempt_at - LeaseMargin) so it fails fast rather than issuing a write
// past its lease.
const LeaseMargin = 5 * time.Second

// WorkerConfig holds the delivery worker's tuning knobs: how it polls and claims
// work, how many deliveries it runs at once, the crash-recovery lease, and the
// retry/backoff and SSRF policy for outgoing HTTP. It is loaded only by the
// worker binary (the api never consumes it), so it is kept out of the shared
// Config to avoid coupling the api's validation to worker settings.
type WorkerConfig struct {
	// PollInterval is how often the worker polls Postgres for due deliveries.
	PollInterval time.Duration
	// ClaimBatch is the maximum number of deliveries claimed per poll.
	ClaimBatch int
	// Concurrency is the maximum number of deliveries attempted at once.
	Concurrency int
	// Lease is how far into the future a claim pushes next_attempt_at, i.e. how
	// long a claimed ('in_flight') delivery is protected before another worker may
	// reclaim it. Must exceed DeliveryTimeout so a slow (not crashed) delivery is
	// not reclaimed and sent twice.
	Lease time.Duration
	// DrainTimeout bounds how long graceful shutdown waits for in-flight
	// deliveries to finish before their contexts are cancelled.
	DrainTimeout time.Duration
	// DeliveryTimeout is the per-request timeout for one outgoing HTTP attempt.
	DeliveryTimeout time.Duration
	// MaxAttempts is the number of attempts after which a delivery is exhausted.
	MaxAttempts int
	// BackoffBase, BackoffFactor and BackoffCap parameterize the exponential
	// backoff (full jitter) between retries.
	BackoffBase   time.Duration
	BackoffFactor float64
	BackoffCap    time.Duration
	// AllowPrivateTargets disables the SSRF guard so the worker may dial
	// loopback/private/link-local IPs. It MUST stay false in production; it exists
	// only for local testing against a private stub.
	AllowPrivateTargets bool
}

// LoadWorkerConfig reads the worker configuration from the environment, applying
// defaults for any unset or empty variable, and returns a validated config.
func LoadWorkerConfig() (WorkerConfig, error) {
	pollInterval, err := getenvDuration(envWorkerPollInterval, defaultWorkerPollInterval)
	if err != nil {
		return WorkerConfig{}, err
	}
	claimBatch, err := getenvInt(envWorkerClaimBatch, defaultWorkerClaimBatch)
	if err != nil {
		return WorkerConfig{}, err
	}
	concurrency, err := getenvInt(envWorkerConcurrency, defaultWorkerConcurrency)
	if err != nil {
		return WorkerConfig{}, err
	}
	lease, err := getenvDuration(envWorkerLease, defaultWorkerLease)
	if err != nil {
		return WorkerConfig{}, err
	}
	drainTimeout, err := getenvDuration(envWorkerDrainTimeout, defaultWorkerDrainTimeout)
	if err != nil {
		return WorkerConfig{}, err
	}
	deliveryTimeout, err := getenvDuration(envDeliveryTimeout, defaultDeliveryTimeout)
	if err != nil {
		return WorkerConfig{}, err
	}
	maxAttempts, err := getenvInt(envDeliveryMaxAttempts, defaultDeliveryMaxAttempts)
	if err != nil {
		return WorkerConfig{}, err
	}
	backoffBase, err := getenvDuration(envBackoffBase, defaultBackoffBase)
	if err != nil {
		return WorkerConfig{}, err
	}
	backoffFactor, err := getenvFloat(envBackoffFactor, defaultBackoffFactor)
	if err != nil {
		return WorkerConfig{}, err
	}
	backoffCap, err := getenvDuration(envBackoffCap, defaultBackoffCap)
	if err != nil {
		return WorkerConfig{}, err
	}
	allowPrivate, err := getenvBool(envAllowPrivateTargets, defaultAllowPrivateTargets)
	if err != nil {
		return WorkerConfig{}, err
	}

	cfg := WorkerConfig{
		PollInterval:        pollInterval,
		ClaimBatch:          claimBatch,
		Concurrency:         concurrency,
		Lease:               lease,
		DrainTimeout:        drainTimeout,
		DeliveryTimeout:     deliveryTimeout,
		MaxAttempts:         maxAttempts,
		BackoffBase:         backoffBase,
		BackoffFactor:       backoffFactor,
		BackoffCap:          backoffCap,
		AllowPrivateTargets: allowPrivate,
	}
	if err := cfg.Validate(); err != nil {
		return WorkerConfig{}, fmt.Errorf("invalid worker configuration: %w", err)
	}
	return cfg, nil
}

// Validate reports whether the worker configuration is usable, returning a clear
// error describing the first problem it finds.
func (c WorkerConfig) Validate() error {
	if c.PollInterval <= 0 {
		return fmt.Errorf("%s must be > 0, got %s", envWorkerPollInterval, c.PollInterval)
	}
	if c.ClaimBatch < 1 {
		return fmt.Errorf("%s must be >= 1, got %d", envWorkerClaimBatch, c.ClaimBatch)
	}
	if c.Concurrency < 1 {
		return fmt.Errorf("%s must be >= 1, got %d", envWorkerConcurrency, c.Concurrency)
	}
	if c.DeliveryTimeout <= 0 {
		return fmt.Errorf("%s must be > 0, got %s", envDeliveryTimeout, c.DeliveryTimeout)
	}
	// The lease must cover a full-timeout attempt for every wave of the batch PLUS
	// a margin for the terminal DB write to land. A claim of ClaimBatch items is
	// drained Concurrency-at-a-time, so it takes ceil(ClaimBatch/Concurrency) waves;
	// the last wave's items sit under their (claim-time) deadline for that long. If
	// the lease is too short, a wave-N item is deadline-cancelled mid-attempt,
	// reclaimed, and -- because attempt_count counts dispatches -- pushed toward
	// premature 'exhausted' under sustained load. Reject that at boot. (ClaimBatch
	// and Concurrency are already validated >= 1 above, so the ceil is safe.)
	waves := (c.ClaimBatch + c.Concurrency - 1) / c.Concurrency
	minLease := time.Duration(waves)*c.DeliveryTimeout + LeaseMargin
	if c.Lease < minLease {
		return fmt.Errorf("%s (%s) must be >= %d wave(s) * %s (%s) + LeaseMargin (%s) = %s; lower %s or raise %s",
			envWorkerLease, c.Lease, waves, envDeliveryTimeout, c.DeliveryTimeout, LeaseMargin, minLease, envWorkerClaimBatch, envWorkerLease)
	}
	if c.DrainTimeout <= 0 {
		// A non-positive drain would either hang shutdown forever or skip draining;
		// require a real bound.
		return fmt.Errorf("%s must be > 0, got %s", envWorkerDrainTimeout, c.DrainTimeout)
	}
	if c.MaxAttempts < 1 {
		return fmt.Errorf("%s must be >= 1, got %d", envDeliveryMaxAttempts, c.MaxAttempts)
	}
	if c.BackoffBase <= 0 {
		return fmt.Errorf("%s must be > 0, got %s", envBackoffBase, c.BackoffBase)
	}
	if c.BackoffFactor < 1 {
		return fmt.Errorf("%s must be >= 1, got %g", envBackoffFactor, c.BackoffFactor)
	}
	if c.BackoffCap < c.BackoffBase {
		return fmt.Errorf("%s (%s) must be >= %s (%s)", envBackoffCap, c.BackoffCap, envBackoffBase, c.BackoffBase)
	}
	return nil
}

// getenvDuration reads a Go duration (e.g. "1s", "500ms") from key, or returns
// def if it is unset or empty.
func getenvDuration(key string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s %q is not a valid duration: %w", key, v, err)
	}
	return d, nil
}

// getenvInt reads an integer from key, or returns def if it is unset or empty.
func getenvInt(key string, def int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s %q is not a valid integer: %w", key, v, err)
	}
	return n, nil
}

// getenvFloat reads a float from key, or returns def if it is unset or empty.
func getenvFloat(key string, def float64) (float64, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, fmt.Errorf("%s %q is not a valid number: %w", key, v, err)
	}
	return f, nil
}

// getenvBool reads a boolean (1/t/true/0/f/false, per strconv) from key, or
// returns def if it is unset or empty.
func getenvBool(key string, def bool) (bool, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s %q is not a valid boolean: %w", key, v, err)
	}
	return b, nil
}
