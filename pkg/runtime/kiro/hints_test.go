package kiro

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHints(t *testing.T) {
	dir := t.TempDir()
	gitDir := filepath.Join(dir, ".git")
	jobDir := filepath.Join(gitDir, "muster", "kiro", "issue-7")
	require.NoError(t, os.MkdirAll(jobDir, 0o750))
	require.NoError(t, writeJob(jobDir, &job{
		Issue: 7, Worktree: "issue-7", WorktreePath: filepath.Join(dir, ".muster", "worktrees", "issue-7"), SessionID: "sess_1",
	}))

	h := NewHints(dir, gitDir)

	tests := []struct {
		name string
		got  string
		want string
	}{
		{name: "attach", got: h.Attach("sess_1", "issue-7"), want: "cd .muster/worktrees/issue-7 && kiro-cli chat --resume-id sess_1"},
		{name: "attach unknown", got: h.Attach("sess_9", "issue-9"), want: "kiro-cli chat --resume-id sess_9"},
		{
			name: "remove", got: h.Remove("sess_1", "issue-7"),
			want: "git worktree remove .muster/worktrees/issue-7 && rm -r .git/muster/kiro/issue-7",
		},
		{
			name: "remove unknown", got: h.Remove("sess_9", "issue-9"),
			want: "git worktree remove .muster/worktrees/<name> && rm -r .git/muster/kiro/<name>",
		},
		{name: "sessions", got: h.Sessions(), want: "kiro-cli chat --list-sessions"},
		{name: "inspect", got: h.InspectSessions(), want: "cat .git/muster/kiro/*/job.json"},
		{name: "worktree", got: h.Worktree("issue-7"), want: ".muster/worktrees/issue-7"},
		{name: "worktree without a name", got: h.Worktree(""), want: ""},
		{name: "worktree is the directory itself", got: h.Worktree("."), want: ""},
		{name: "worktree of two elements", got: h.Worktree("a/b"), want: ""},
		{name: "worktree outside", got: h.Worktree("../x"), want: ""},
		{name: "jobs", got: h.Jobs(), want: ".git/muster/kiro"},
		{name: "no git directory", got: Hints{}.Attach("sess_1", "issue-7"), want: "kiro-cli chat --resume-id sess_1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.got)
		})
	}
}

func TestHints_JobNotTrusted(t *testing.T) {
	const (
		attach = "cd .muster/worktrees/issue-7 && kiro-cli chat --resume-id sess_1"
		remove = "git worktree remove .muster/worktrees/issue-7 && rm -r .git/muster/kiro/issue-7"
	)

	tests := []struct {
		name       string
		jobDir     string
		id         string
		wantAttach string
		wantRemove string
		job        job
	}{
		{
			name: "another worktree", jobDir: "issue-7", id: "sess_1", job: job{Worktree: "issue-8", WorktreePath: "/work/other"},
			wantAttach: attach, wantRemove: remove,
		},
		{
			name: "shell syntax", jobDir: "issue-7", id: "sess_1", job: job{Worktree: "../../x; true", WorktreePath: "/tmp; true"},
			wantAttach: attach, wantRemove: remove,
		},
		{name: "no worktree", jobDir: "issue-7", id: "sess_1", wantAttach: attach, wantRemove: remove},
		{
			name: "job directory with a space and a quote", jobDir: "it's 7", id: "sess_1",
			wantAttach: `cd '.muster/worktrees/it'\''s 7' && kiro-cli chat --resume-id sess_1`,
			wantRemove: `git worktree remove '.muster/worktrees/it'\''s 7' && rm -r '.git/muster/kiro/it'\''s 7'`,
		},
		{
			name: "session id with shell syntax", jobDir: "issue-7", id: "sess_1; true",
			wantAttach: "cd .muster/worktrees/issue-7 && kiro-cli chat --resume-id 'sess_1; true'", wantRemove: remove,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			gitDir := filepath.Join(dir, ".git")
			jobDir := filepath.Join(jobsRoot(gitDir), tt.jobDir)
			require.NoError(t, os.MkdirAll(jobDir, 0o750))

			tt.job.SessionID = tt.id
			require.NoError(t, writeJob(jobDir, &tt.job))

			h := NewHints(dir, gitDir)

			assert.Equal(t, tt.wantAttach, h.Attach(tt.id, tt.jobDir))
			assert.Equal(t, tt.wantRemove, h.Remove(tt.id, tt.jobDir))
		})
	}
}

// Of two workers whose jobs claim one session id, each gets the hints of its own worktree and job directory, whichever
// name sorts first, also when its own job.json is gone.
func TestHints_TwoJobs(t *testing.T) {
	tests := []struct {
		name  string
		own   string
		other string
		noJob bool
	}{
		{name: "the other job sorts first", own: "issue-7", other: "issue-10"},
		{name: "the own job sorts first", own: "issue-10", other: "issue-7"},
		{name: "no job of its own", own: "issue-7", other: "issue-10", noJob: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			gitDir := filepath.Join(dir, ".git")

			for _, name := range []string{tt.own, tt.other} {
				jobDir := filepath.Join(jobsRoot(gitDir), name)
				require.NoError(t, os.MkdirAll(jobDir, 0o750))

				if name == tt.own && tt.noJob {
					continue
				}

				require.NoError(t, writeJob(jobDir, &job{Worktree: name, SessionID: "sess_1"}))
			}

			h := NewHints(dir, gitDir)

			assert.Equal(t, "cd .muster/worktrees/"+tt.own+" && kiro-cli chat --resume-id sess_1", h.Attach("sess_1", tt.own))
			assert.Equal(t, "git worktree remove .muster/worktrees/"+tt.own+" && rm -r .git/muster/kiro/"+tt.own, h.Remove("sess_1", tt.own))
		})
	}
}

// A worker whose worktree name is empty, invalid or has no job directory gets the generic hints, also when a job claims
// its session id.
func TestHints_NoJobDirectory(t *testing.T) {
	dir := t.TempDir()
	gitDir := filepath.Join(dir, ".git")
	jobDir := filepath.Join(jobsRoot(gitDir), "issue-10")
	require.NoError(t, os.MkdirAll(jobDir, 0o750))
	require.NoError(t, writeJob(jobDir, &job{Worktree: "issue-10", SessionID: "sess_1"}))
	require.NoError(t, os.MkdirAll(filepath.Join(gitDir, "muster", "x"), 0o750))

	h := NewHints(dir, gitDir)

	for _, name := range []string{"", ".", "..", "../x", "a/b", "issue-7"} {
		t.Run("worktree "+name, func(t *testing.T) {
			assert.Equal(t, "kiro-cli chat --resume-id sess_1", h.Attach("sess_1", name))
			assert.Equal(t, "git worktree remove .muster/worktrees/<name> && rm -r .git/muster/kiro/<name>", h.Remove("sess_1", name))
		})
	}
}

// The job directory of a worker that was removed may be there again, of a worker that another run started for the same
// issue. The hints for the first one must not name the worktree of the second, also before its job has the session id.
func TestHints_JobOfAnotherSession(t *testing.T) {
	tests := []struct {
		name   string
		stream string
		job    job
	}{
		{name: "in the job", job: job{Worktree: "issue-7", SessionID: "sess_2"}},
		{
			name: "in the stream", job: job{Worktree: "issue-7"},
			stream: `{"type":"sessionStarted","data":{"sessionId":"sess_2"}}` + "\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			gitDir := filepath.Join(dir, ".git")
			jobDir := filepath.Join(jobsRoot(gitDir), "issue-7")
			writeFile(t, tt.stream, jobDir, streamFile)
			require.NoError(t, writeJob(jobDir, &tt.job))

			h := NewHints(dir, gitDir)

			assert.Equal(t, "kiro-cli chat --resume-id sess_1", h.Attach("sess_1", "issue-7"))
			assert.Equal(t, "git worktree remove .muster/worktrees/<name> && rm -r .git/muster/kiro/<name>", h.Remove("sess_1", "issue-7"))
		})
	}
}

func TestHints_Remove_GitDirOutside(t *testing.T) {
	gitDir := filepath.Join(t.TempDir(), "git dirs", "repo")
	jobs := filepath.ToSlash(jobsRoot(gitDir))
	jobDir := filepath.Join(jobsRoot(gitDir), "issue-7")
	require.NoError(t, os.MkdirAll(jobDir, 0o750))
	require.NoError(t, writeJob(jobDir, &job{SessionID: "sess_1"}))

	h := NewHints(t.TempDir(), gitDir)

	assert.Equal(t, "git worktree remove .muster/worktrees/issue-7 && rm -r '"+jobs+"/issue-7'", h.Remove("sess_1", "issue-7"))
	assert.Equal(t, "git worktree remove .muster/worktrees/<name> && rm -r '"+jobs+"'/<name>", h.Remove("sess_9", "issue-9"))
}

func TestHints_InspectSessions_GitDirOutside(t *testing.T) {
	gitDir := filepath.Join(t.TempDir(), "git dirs", "repo")
	jobs := filepath.ToSlash(jobsRoot(gitDir))

	h := NewHints(t.TempDir(), gitDir)

	assert.Equal(t, "cat '"+jobs+"'/*/job.json", h.InspectSessions())
}
