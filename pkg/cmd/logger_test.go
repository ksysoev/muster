package cmd

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInitLogger(t *testing.T) {
	tests := []struct {
		name    string
		flags   cmdFlags
		wantErr bool
	}{
		{
			name: "Valid log level with text format",
			flags: cmdFlags{
				LogLevel:   "info",
				TextFormat: true,
				version:    "1.0.0",
				appName:    "test-app",
			},
			wantErr: false,
		},
		{
			name: "Valid log level with JSON format",
			flags: cmdFlags{
				LogLevel:   "debug",
				TextFormat: false,
				version:    "1.0.0",
				appName:    "test-app",
			},
			wantErr: false,
		},
		{
			name: "Invalid log level",
			flags: cmdFlags{
				LogLevel:   "invalid",
				TextFormat: true,
				version:    "1.0.0",
				appName:    "test-app",
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := initLogger(&tt.flags)

			if tt.wantErr {
				assert.ErrorContains(t, err, `invalid log level: slog: level string "invalid"`)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// failingHandler is a slog.Handler whose Handle fails with err.
type failingHandler struct {
	slog.Handler
	err error
}

// Handle returns the error of h.
func (h failingHandler) Handle(context.Context, slog.Record) error { return h.err }

func TestContextHandler_Handle(t *testing.T) {
	var r slog.Record

	require.NoError(t, ContextHandler{Handler: failingHandler{}}.Handle(t.Context(), r))

	err := ContextHandler{Handler: failingHandler{err: io.ErrShortWrite}}.Handle(t.Context(), r)
	require.ErrorIs(t, err, io.ErrShortWrite)
	assert.EqualError(t, err, "failed to handle the log record: short write")
}
