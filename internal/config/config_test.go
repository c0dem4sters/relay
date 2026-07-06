package config

import "testing"

func TestLoadDefaults(t *testing.T) {
	// Force every var to empty so Load falls back to its defaults.
	for _, k := range []string{envAPIAddr, envWorkerAddr, envDatabaseURL, envLogLevel} {
		t.Setenv(k, "")
	}

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() returned unexpected error: %v", err)
	}

	if cfg.APIAddr != ":8080" {
		t.Errorf("APIAddr = %q, want %q", cfg.APIAddr, ":8080")
	}
	if cfg.WorkerAddr != ":8081" {
		t.Errorf("WorkerAddr = %q, want %q", cfg.WorkerAddr, ":8081")
	}
	if cfg.LogLevel != "info" {
		t.Errorf("LogLevel = %q, want %q", cfg.LogLevel, "info")
	}
	if cfg.DatabaseURL != "" {
		t.Errorf("DatabaseURL = %q, want empty", cfg.DatabaseURL)
	}
}

func TestLoadOverrides(t *testing.T) {
	t.Setenv(envAPIAddr, ":9090")
	t.Setenv(envWorkerAddr, ":9091")
	t.Setenv(envDatabaseURL, "postgres://localhost:5432/relay")
	t.Setenv(envLogLevel, "DEBUG") // also verifies case normalization

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() returned unexpected error: %v", err)
	}

	if cfg.APIAddr != ":9090" {
		t.Errorf("APIAddr = %q, want %q", cfg.APIAddr, ":9090")
	}
	if cfg.WorkerAddr != ":9091" {
		t.Errorf("WorkerAddr = %q, want %q", cfg.WorkerAddr, ":9091")
	}
	if cfg.DatabaseURL != "postgres://localhost:5432/relay" {
		t.Errorf("DatabaseURL = %q, want %q", cfg.DatabaseURL, "postgres://localhost:5432/relay")
	}
	if cfg.LogLevel != "debug" {
		t.Errorf("LogLevel = %q, want %q (lower-cased)", cfg.LogLevel, "debug")
	}
}

func TestLoadRejectsInvalid(t *testing.T) {
	t.Setenv(envLogLevel, "trace") // not a valid slog level
	if _, err := Load(); err == nil {
		t.Fatal("Load() with invalid log level: got nil error, want error")
	}
}

func TestValidate(t *testing.T) {
	base := Config{APIAddr: ":8080", WorkerAddr: ":8081", LogLevel: "info"}

	tests := []struct {
		name    string
		mutate  func(c *Config)
		wantErr bool
	}{
		{"valid defaults", func(*Config) {}, false},
		{"valid debug", func(c *Config) { c.LogLevel = "debug" }, false},
		{"valid warn", func(c *Config) { c.LogLevel = "warn" }, false},
		{"valid error", func(c *Config) { c.LogLevel = "error" }, false},
		{"valid host:port", func(c *Config) { c.APIAddr = "127.0.0.1:8080" }, false},
		{"valid nondefault host:port", func(c *Config) { c.APIAddr = "127.0.0.1:9000" }, false},
		{"empty api addr", func(c *Config) { c.APIAddr = "" }, true},
		{"empty worker addr", func(c *Config) { c.WorkerAddr = "" }, true},
		{"malformed api addr", func(c *Config) { c.APIAddr = "not-an-addr" }, true},
		{"malformed worker addr", func(c *Config) { c.WorkerAddr = "8081" }, true},
		{"port out of range", func(c *Config) { c.APIAddr = ":99999" }, true},
		{"non-numeric port", func(c *Config) { c.APIAddr = ":notaport" }, true},
		{"negative port", func(c *Config) { c.APIAddr = ":-1" }, true},
		{"empty port", func(c *Config) { c.APIAddr = "localhost:" }, true},
		{"worker port out of range", func(c *Config) { c.WorkerAddr = ":99999" }, true},
		{"unknown log level", func(c *Config) { c.LogLevel = "verbose" }, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := base
			tt.mutate(&cfg)
			err := cfg.Validate()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate() error = %v, wantErr = %v", err, tt.wantErr)
			}
		})
	}
}
