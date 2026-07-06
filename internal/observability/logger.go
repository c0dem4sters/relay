// Package observability provides structured logging (and, in later increments,
// metrics) for the relay binaries. It depends only on the standard library and
// must not import HTTP, database, or other infrastructure packages.
package observability

import (
	"log/slog"
	"os"
)

// NewLogger returns a JSON slog.Logger writing to stderr at the given level.
// The level string is parsed leniently (case-insensitive, "debug"/"info"/
// "warn"/"error"); any unrecognized value falls back to info without panicking,
// so a bad config value degrades gracefully rather than crashing the process.
func NewLogger(level string) *slog.Logger {
	lvl := slog.LevelInfo
	if err := lvl.UnmarshalText([]byte(level)); err != nil {
		lvl = slog.LevelInfo
	}

	handler := slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: lvl})
	return slog.New(handler)
}
