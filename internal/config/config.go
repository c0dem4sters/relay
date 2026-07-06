// Package config loads and validates process configuration from the
// environment (12-factor). It depends only on the standard library and must
// not import HTTP, database, or other infrastructure packages.
package config

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

// Environment variable names. All are prefixed with RELAY_ so the three
// binaries share one, collision-free namespace.
const (
	envAPIAddr     = "RELAY_API_ADDR"
	envWorkerAddr  = "RELAY_WORKER_ADDR"
	envDatabaseURL = "RELAY_DATABASE_URL"
	envLogLevel    = "RELAY_LOG_LEVEL"
)

// Defaults applied when an environment variable is unset or empty.
const (
	defaultAPIAddr    = ":8080"
	defaultWorkerAddr = ":8081"
	defaultLogLevel   = "info"
)

// validLogLevels is the set of accepted (lower-cased) slog levels.
var validLogLevels = map[string]struct{}{
	"debug": {},
	"info":  {},
	"warn":  {},
	"error": {},
}

// Config holds all runtime configuration shared by the api and worker binaries.
type Config struct {
	// APIAddr is the listen address for the api HTTP server, e.g. ":8080".
	APIAddr string
	// WorkerAddr is the listen address for the worker's health server, e.g. ":8081".
	WorkerAddr string
	// DatabaseURL is the Postgres DSN. May be empty in the MVP skeleton; it is
	// not consumed until the DB layer lands in a later task.
	DatabaseURL string
	// LogLevel is one of: debug, info, warn, error.
	LogLevel string
}

// Load reads configuration from the environment, applying defaults for any
// unset or empty variable, and returns a validated Config. It returns an error
// if the resulting configuration is invalid.
func Load() (Config, error) {
	cfg := Config{
		APIAddr:     getenv(envAPIAddr, defaultAPIAddr),
		WorkerAddr:  getenv(envWorkerAddr, defaultWorkerAddr),
		DatabaseURL: os.Getenv(envDatabaseURL),
		LogLevel:    strings.ToLower(getenv(envLogLevel, defaultLogLevel)),
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("invalid configuration: %w", err)
	}
	return cfg, nil
}

// Validate reports whether the configuration is usable, returning a clear error
// describing the first problem it finds.
func (c Config) Validate() error {
	if err := validateAddr(envAPIAddr, c.APIAddr); err != nil {
		return err
	}
	if err := validateAddr(envWorkerAddr, c.WorkerAddr); err != nil {
		return err
	}
	if _, ok := validLogLevels[c.LogLevel]; !ok {
		return fmt.Errorf("log level %q is not one of debug, info, warn, error", c.LogLevel)
	}
	return nil
}

// validateAddr checks that addr is a non-empty, well-formed host:port listen
// address (host may be empty, as in ":8080"), and that the port is numeric and
// within the valid TCP range [1, 65535]. net.SplitHostPort alone accepts an
// empty, non-numeric, or out-of-range port, which would otherwise only surface
// later at listen time.
func validateAddr(name, addr string) error {
	if addr == "" {
		return fmt.Errorf("%s must not be empty", name)
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%s %q is not a valid host:port address: %w", name, addr, err)
	}
	if port == "" {
		return fmt.Errorf("%s %q is missing a port", name, addr)
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		return fmt.Errorf("%s %q has a non-numeric port %q", name, addr, port)
	}
	if n < 1 || n > 65535 {
		return fmt.Errorf("%s %q port %d is out of range [1, 65535]", name, addr, n)
	}
	return nil
}

// getenv returns the value of the environment variable key, or def if it is
// unset or empty.
func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
