package config

import (
	"testing"
	"time"
)

// workerEnvVars is every env var LoadWorkerConfig reads; tests clear them so the
// process environment cannot leak into a case.
var workerEnvVars = []string{
	envWorkerPollInterval, envWorkerClaimBatch, envWorkerConcurrency, envWorkerLease,
	envWorkerDrainTimeout, envDeliveryTimeout, envDeliveryMaxAttempts,
	envBackoffBase, envBackoffFactor, envBackoffCap, envAllowPrivateTargets,
}

func clearWorkerEnv(t *testing.T) {
	t.Helper()
	for _, k := range workerEnvVars {
		t.Setenv(k, "")
	}
}

func TestLoadWorkerConfigDefaults(t *testing.T) {
	clearWorkerEnv(t)

	cfg, err := LoadWorkerConfig()
	if err != nil {
		t.Fatalf("LoadWorkerConfig() returned unexpected error: %v", err)
	}

	if cfg.PollInterval != defaultWorkerPollInterval {
		t.Errorf("PollInterval = %s, want %s", cfg.PollInterval, defaultWorkerPollInterval)
	}
	if cfg.ClaimBatch != defaultWorkerClaimBatch {
		t.Errorf("ClaimBatch = %d, want %d", cfg.ClaimBatch, defaultWorkerClaimBatch)
	}
	if cfg.Concurrency != defaultWorkerConcurrency {
		t.Errorf("Concurrency = %d, want %d", cfg.Concurrency, defaultWorkerConcurrency)
	}
	if cfg.Lease != defaultWorkerLease {
		t.Errorf("Lease = %s, want %s", cfg.Lease, defaultWorkerLease)
	}
	if cfg.MaxAttempts != defaultDeliveryMaxAttempts {
		t.Errorf("MaxAttempts = %d, want %d", cfg.MaxAttempts, defaultDeliveryMaxAttempts)
	}
	if cfg.BackoffFactor != defaultBackoffFactor {
		t.Errorf("BackoffFactor = %g, want %g", cfg.BackoffFactor, defaultBackoffFactor)
	}
	if cfg.AllowPrivateTargets {
		t.Error("AllowPrivateTargets defaulted true; the SSRF guard must be on by default")
	}
	// The default batch must not exceed the default concurrency (single wave), and
	// LoadWorkerConfig above already ran Validate, so the default lease covers it.
	if cfg.ClaimBatch != cfg.Concurrency {
		t.Errorf("default ClaimBatch (%d) should equal Concurrency (%d) so a claim is a single wave", cfg.ClaimBatch, cfg.Concurrency)
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("default config fails the batch/lease invariant: %v", err)
	}
}

func TestLoadWorkerConfigOverrides(t *testing.T) {
	clearWorkerEnv(t)
	t.Setenv(envWorkerPollInterval, "250ms")
	t.Setenv(envWorkerClaimBatch, "5")
	t.Setenv(envWorkerConcurrency, "3")
	t.Setenv(envWorkerLease, "15s")
	t.Setenv(envDeliveryTimeout, "4s")
	t.Setenv(envDeliveryMaxAttempts, "6")
	t.Setenv(envBackoffBase, "500ms")
	t.Setenv(envBackoffFactor, "3")
	t.Setenv(envBackoffCap, "1m")
	t.Setenv(envAllowPrivateTargets, "true")

	cfg, err := LoadWorkerConfig()
	if err != nil {
		t.Fatalf("LoadWorkerConfig() returned unexpected error: %v", err)
	}
	if cfg.PollInterval != 250*time.Millisecond {
		t.Errorf("PollInterval = %s, want 250ms", cfg.PollInterval)
	}
	if cfg.ClaimBatch != 5 || cfg.Concurrency != 3 {
		t.Errorf("ClaimBatch/Concurrency = %d/%d, want 5/3", cfg.ClaimBatch, cfg.Concurrency)
	}
	if cfg.Lease != 15*time.Second || cfg.DeliveryTimeout != 4*time.Second {
		t.Errorf("Lease/DeliveryTimeout = %s/%s, want 15s/4s", cfg.Lease, cfg.DeliveryTimeout)
	}
	if cfg.BackoffFactor != 3 {
		t.Errorf("BackoffFactor = %g, want 3", cfg.BackoffFactor)
	}
	if !cfg.AllowPrivateTargets {
		t.Error("AllowPrivateTargets = false, want true (was set)")
	}
}

func TestLoadWorkerConfigRejectsInvalid(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
	}{
		{"bad duration", map[string]string{envWorkerPollInterval: "soon"}},
		{"bad int", map[string]string{envWorkerClaimBatch: "lots"}},
		{"bad float", map[string]string{envBackoffFactor: "double"}},
		{"bad bool", map[string]string{envAllowPrivateTargets: "maybe"}},
		{"lease below timeout", map[string]string{envWorkerLease: "2s", envDeliveryTimeout: "5s"}},
		// lease exceeds timeout only by an epsilon: still rejected (needs the margin).
		{"lease margin too small", map[string]string{envWorkerLease: "10s", envDeliveryTimeout: "10s"}},
		{"zero drain", map[string]string{envWorkerDrainTimeout: "0s"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearWorkerEnv(t)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			if _, err := LoadWorkerConfig(); err == nil {
				t.Fatal("LoadWorkerConfig() = nil error, want error")
			}
		})
	}
}

func TestWorkerConfigValidate(t *testing.T) {
	// Single-wave valid baseline: ClaimBatch == Concurrency, so minLease is
	// 1*DeliveryTimeout + LeaseMargin = 15s, comfortably under Lease=30s.
	valid := WorkerConfig{
		PollInterval:    time.Second,
		ClaimBatch:      8,
		Concurrency:     8,
		Lease:           30 * time.Second,
		DrainTimeout:    10 * time.Second,
		DeliveryTimeout: 10 * time.Second,
		MaxAttempts:     5,
		BackoffBase:     time.Second,
		BackoffFactor:   2,
		BackoffCap:      time.Minute,
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}

	// A batch spanning multiple waves is allowed when the lease covers them:
	// ceil(20/8)=3 waves -> minLease = 3*10s + 5s = 35s.
	multiWave := valid
	multiWave.ClaimBatch = 20
	multiWave.Concurrency = 8
	multiWave.DeliveryTimeout = 10 * time.Second
	multiWave.Lease = 3*10*time.Second + LeaseMargin
	if err := multiWave.Validate(); err != nil {
		t.Fatalf("multi-wave config with an adequate lease rejected: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*WorkerConfig)
	}{
		{"zero poll", func(c *WorkerConfig) { c.PollInterval = 0 }},
		{"zero batch", func(c *WorkerConfig) { c.ClaimBatch = 0 }},
		{"zero concurrency", func(c *WorkerConfig) { c.Concurrency = 0 }},
		{"lease equals timeout", func(c *WorkerConfig) { c.Lease = c.DeliveryTimeout }},
		{"lease margin too small", func(c *WorkerConfig) { c.Lease = c.DeliveryTimeout + time.Millisecond }},
		// Oversized batch: ceil(20/8)=3 waves need 35s, but a single-wave-sized lease
		// is provided -> rejected (prevents silent over-exhaustion under load).
		{"oversized batch for lease", func(c *WorkerConfig) {
			c.ClaimBatch = 20
			c.Concurrency = 8
			c.DeliveryTimeout = 10 * time.Second
			c.Lease = c.DeliveryTimeout + LeaseMargin
		}},
		{"zero drain", func(c *WorkerConfig) { c.DrainTimeout = 0 }},
		{"zero max attempts", func(c *WorkerConfig) { c.MaxAttempts = 0 }},
		{"zero base", func(c *WorkerConfig) { c.BackoffBase = 0 }},
		{"factor below one", func(c *WorkerConfig) { c.BackoffFactor = 0.5 }},
		{"cap below base", func(c *WorkerConfig) { c.BackoffCap = c.BackoffBase / 2 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := valid
			tt.mutate(&c)
			if err := c.Validate(); err == nil {
				t.Fatal("Validate() = nil, want error")
			}
		})
	}
}
