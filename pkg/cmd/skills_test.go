package cmd

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/skills"
)

// runSkills runs "muster skills" with args in an empty directory, with no program in PATH, and returns its output.
func runSkills(t *testing.T, args ...string) (string, error) {
	t.Helper()
	t.Chdir(t.TempDir())
	t.Setenv("PATH", "")

	cmd := InitCommand(BuildInfo{AppName: "muster"})

	var out bytes.Buffer

	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(append([]string{"skills"}, args...))

	err := cmd.Execute()

	return out.String(), err
}

func TestSkillsList(t *testing.T) {
	out, err := runSkills(t, "list")

	require.NoError(t, err)
	assert.Regexp(t, `(?m)^implement-issue  Take a GitHub issue .+\.$`, out)

	list, err := skills.List()
	require.NoError(t, err)

	for _, skill := range list {
		assert.Contains(t, out, skill.Name)
		assert.Contains(t, out, skill.Description+"\n")
	}
}

func TestSkillsList_WriteFails(t *testing.T) {
	require.ErrorIs(t, printSkills(failingWriter{}), io.ErrClosedPipe)
}

func TestSkillsExport(t *testing.T) {
	out, err := runSkills(t, "export", "implement-issue", "./new/skills")

	path := filepath.Join("new", "skills", "implement-issue", "SKILL.md")

	require.NoError(t, err)
	assert.Equal(t, path+"\n", out)
	assert.FileExists(t, path)
}

func TestSkills_Refusals(t *testing.T) {
	existing := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(existing, "implement-issue"), 0o750))

	tests := []struct {
		name    string
		wantErr string
		args    []string
	}{
		{name: "existing skill", args: []string{"export", "implement-issue", existing}, wantErr: "implement-issue already exists"},
		{name: "unknown skill", args: []string{"export", "nope", "x"}, wantErr: `unknown skill "nope": must be one of implement-issue`},
		{name: "no directory", args: []string{"export", "implement-issue"}, wantErr: "accepts 2 arg(s), received 1"},
		{name: "unknown command", args: []string{"nope"}, wantErr: `unknown command "nope"`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := runSkills(t, tt.args...)

			require.ErrorContains(t, err, tt.wantErr)
			assert.NotContains(t, out, "SKILL.md")
		})
	}
}
