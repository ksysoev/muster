package cmd

import (
	"bytes"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInitCommand(t *testing.T) {
	cmd := InitCommand(BuildInfo{
		AppName: "app",
	})

	assert.Equal(t, "app", cmd.Use)
	assert.NotEmpty(t, cmd.Short)

	names := make([]string, 0, len(cmd.Commands()))
	for _, c := range cmd.Commands() {
		names = append(names, c.Name())
	}

	assert.ElementsMatch(t, []string{"version", "run", "status", "plan", "answer", "skills"}, names)

	assert.Equal(t, "info", cmd.PersistentFlags().Lookup("log-level").DefValue)
	assert.Equal(t, "true", cmd.PersistentFlags().Lookup("log-text").DefValue)
	assert.Empty(t, cmd.PersistentFlags().Lookup("config").DefValue)
}

func TestVersionCommand(t *testing.T) {
	tests := []struct {
		name    string
		version string
	}{
		{name: "default version", version: "dev"},
		{name: "injected version", version: "v1.2.3"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := InitCommand(BuildInfo{Version: tt.version, AppName: "app"})

			var out bytes.Buffer

			cmd.SetOut(&out)
			cmd.SetArgs([]string{"version"})

			require.NoError(t, cmd.Execute())
			assert.Equal(t, tt.version+"\n", out.String())
		})
	}
}

func TestRootCommand_ShowsHelp(t *testing.T) {
	cmd := InitCommand(BuildInfo{Version: "dev", AppName: "app"})

	var out bytes.Buffer

	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--log-level=error"})

	require.NoError(t, cmd.Execute())
	assert.Contains(t, out.String(), "version")
}

func TestRootCommand_InvalidLogLevel(t *testing.T) {
	cmd := InitCommand(BuildInfo{Version: "dev", AppName: "app"})

	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"--log-level=bogus"})

	require.Error(t, cmd.Execute())
}

// failingWriter is an io.Writer that takes nothing.
type failingWriter struct{}

// Write fails with io.ErrClosedPipe.
func (failingWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestVersionCommand_WriteFails(t *testing.T) {
	cmd := newVersionCommand(&cmdFlags{version: "dev"})
	cmd.SetOut(failingWriter{})
	cmd.SetArgs(nil)

	err := cmd.RunE(cmd, nil)
	require.ErrorIs(t, err, io.ErrClosedPipe)
	assert.ErrorContains(t, err, "failed to print the version: ")
}
