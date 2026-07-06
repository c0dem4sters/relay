package observability

import (
	"context"
	"log/slog"
	"testing"
)

func TestNewLoggerConstructs(t *testing.T) {
	tests := []struct {
		name  string
		level string
	}{
		{"debug", "debug"},
		{"info", "info"},
		{"warn", "warn"},
		{"error", "error"},
		{"uppercase", "INFO"},
		{"invalid", "bogus"},
		{"empty", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logger := NewLogger(tt.level)
			if logger == nil {
				t.Fatal("NewLogger returned nil")
			}
			// Must not panic for any input, valid or not.
			logger.Info("constructed", "level", tt.level)
		})
	}
}

func TestNewLoggerRespectsValidLevel(t *testing.T) {
	logger := NewLogger("debug")
	ctx := context.Background()
	if !logger.Enabled(ctx, slog.LevelDebug) {
		t.Error("debug level should be enabled when level=debug")
	}
}

func TestNewLoggerInvalidDefaultsToInfo(t *testing.T) {
	logger := NewLogger("not-a-level")
	ctx := context.Background()
	if !logger.Enabled(ctx, slog.LevelInfo) {
		t.Error("info should be enabled at the default level")
	}
	if logger.Enabled(ctx, slog.LevelDebug) {
		t.Error("debug should be disabled at the default (info) level")
	}
}
