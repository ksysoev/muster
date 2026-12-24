package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"os"
)

// ContextHandler is a custom slog.Handler that enriches log records with application-specific attributes.
// It embeds a slog.Handler and adds the application name and version.
type ContextHandler struct {
	slog.Handler
	ver string
	app string
}

// Handle enriches a log record with the "app" and "ver" attributes before delegating to the embedded handler.
// Returns error if the embedded handler fails.
//
//nolint:gocritic // slog.Handler requires the record to be passed by value
func (h ContextHandler) Handle(ctx context.Context, r slog.Record) error {
	r.AddAttrs(slog.String("app", h.app), slog.String("ver", h.ver))

	if err := h.Handler.Handle(ctx, r); err != nil {
		return fmt.Errorf("failed to handle the log record: %w", err)
	}

	return nil
}

// initLogger initializes the default logger for the application using slog.
// It returns an error if the log level in flags is not valid.
func initLogger(flags *cmdFlags) error {
	var logLevel slog.Level
	if err := logLevel.UnmarshalText([]byte(flags.LogLevel)); err != nil {
		return fmt.Errorf("invalid log level: %w", err)
	}

	options := &slog.HandlerOptions{
		Level: logLevel,
	}

	var logHandler slog.Handler
	if flags.TextFormat {
		logHandler = slog.NewTextHandler(os.Stdout, options)
	} else {
		logHandler = slog.NewJSONHandler(os.Stdout, options)
	}

	ctxHandler := &ContextHandler{
		Handler: logHandler,
		ver:     flags.version,
		app:     flags.appName,
	}

	slog.SetDefault(slog.New(ctxHandler))

	return nil
}
