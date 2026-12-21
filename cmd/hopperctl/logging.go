package main

import (
	"log/slog"
	"os"
	"strings"
)

// newLogger builds a text-handler slog.Logger writing to stderr, per
// docs/ARCHITECTURE.md's structured-logging convention (no package-level default
// logger — constructed explicitly and passed in). Text, not JSON: unlike
// hopperd, hopperctl's log output is read directly by an operator's
// terminal or `journalctl`/Console.app, not shipped to a log aggregator.
func newLogger(level string) *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: parseLogLevel(level)}))
}

// parseLogLevel maps hopperctl.yaml's log_level to a slog level; anything
// unknown is info.
func parseLogLevel(level string) slog.Level {
	switch strings.ToLower(level) {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
