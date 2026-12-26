package kiro

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

func TestRuntime_CheckAgents(t *testing.T) {
	tests := []struct {
		want      error
		name      string
		path      string
		says      string
		loggedOut bool
		noEngine  bool
	}{
		{name: "installed and logged in"},
		{name: "not installed", path: "muster-test-no-such-kiro-cli", want: ErrNotFound, says: "kiro-cli login"},
		{name: "logged out", loggedOut: true, want: ErrNotLoggedIn, says: "kiro-cli login"},
		{
			name: "does not know the engine", noEngine: true, want: ErrNoEngine,
			says: "update Kiro CLI with kiro-cli update (error: unexpected argument '--agent-engine' found)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)

			if tt.path != "" {
				tr.r.runner = ExecRunner{Path: tt.path}
			}

			if tt.loggedOut {
				t.Setenv("FAKE_LOGGED_OUT", "1")
			}

			if tt.noEngine {
				t.Setenv("FAKE_NO_ENGINE", "1")
			}

			err := tr.r.CheckAgents(t.Context())

			if tt.want == nil {
				require.NoError(t, err)

				return
			}

			require.ErrorIs(t, err, tt.want)
			assert.ErrorContains(t, err, tt.says, "the message says what to do")
		})
	}
}

// A check of the engine that fails for another reason does not send the user to update Kiro CLI.
func TestRuntime_CheckAgents_ChatFails(t *testing.T) {
	tr := newTestRepo(t)
	writeFile(t, "#!/bin/sh\n[ \"$1\" != chat ] || { echo 'error: bad settings' >&2; exit 1; }\n", tr.fake)

	err := tr.r.CheckAgents(t.Context())

	require.NotErrorIs(t, err, ErrNoEngine)
	require.ErrorContains(t, err, "error: bad settings")
}

func TestRuntime_CheckSkill(t *testing.T) {
	const name = "my-skill"

	tests := []struct {
		name string
		// root is where the skill is, in the home directory when user is true and else in the checkout. Empty means nowhere.
		root         string
		user         bool
		commit       bool
		push         bool
		want         bool
		checkoutOnly bool
	}{
		{name: "missing"},
		{name: "user's kiro skills", root: ".kiro/skills", user: true, want: true},
		{name: "user's agent skills", root: ".agents/skills", user: true, want: true},
		{name: "claude's skills only", root: ".claude/skills", user: true},
		{name: "kiro skills on origin", root: ".kiro/skills", commit: true, push: true, want: true},
		{name: "agent skills on origin", root: ".agents/skills", commit: true, push: true, want: true},
		{name: "kiro skills in the checkout only", root: ".kiro/skills", checkoutOnly: true},
		{name: "agent skills in the checkout only", root: ".agents/skills", checkoutOnly: true},
		{name: "committed and not pushed", root: ".kiro/skills", commit: true, checkoutOnly: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			home := t.TempDir()
			t.Setenv("HOME", home)

			base := tr.dir
			if tt.user {
				base = home
			}

			file := filepath.Join(base, filepath.FromSlash(tt.root), name, "SKILL.md")

			if tt.root != "" {
				writeFile(t, "x", file)
			}

			if tt.commit {
				gitIn(t, tr.dir, "add", "-A")
				gitIn(t, tr.dir, "commit", "-q", "-m", "skill")
			}

			if tt.push {
				gitIn(t, tr.dir, "push", "-q", "origin", "main")
			}

			err := tr.r.CheckSkill(t.Context(), name)

			if tt.want {
				require.NoError(t, err)

				return
			}

			require.ErrorIs(t, err, ErrNoSkill)

			for _, want := range []string{
				"my-skill/SKILL.md", filepath.Join(home, ".kiro", "skills"), filepath.Join(home, ".agents", "skills"),
				".kiro/skills or .agents/skills of origin/main as last fetched",
			} {
				require.ErrorContains(t, err, want)
			}

			assert.Equal(t, tt.checkoutOnly, strings.Contains(err.Error(), file+" is only in the checkout"), err)
		})
	}
}

// linkFile makes the symbolic link at the path link in dir, with its directories, to target.
func linkFile(t *testing.T, dir, link, target string) {
	t.Helper()

	path := filepath.Join(dir, filepath.FromSlash(link))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.Symlink(target, path))
}

// pushAll commits everything in the checkout and pushes it.
func pushAll(t *testing.T, tr *testRepo) {
	t.Helper()
	gitIn(t, tr.dir, "add", "-A")
	gitIn(t, tr.dir, "commit", "-q", "-m", "skill")
	gitIn(t, tr.dir, "push", "-q", "origin", "main")
}

// A worktree has the links of the default branch, and Kiro follows them. ROOT stands for each directory of skills.
func TestRuntime_CheckSkill_Links(t *testing.T) {
	const (
		notCommitted = "is only in the checkout"
		outside      = "which is outside the repository: link to a place inside it, or give the path of the skill file"
	)

	tests := []struct {
		// links are the committed links and their targets.
		links map[string]string
		name  string
		// unwanted is not in the error.
		unwanted string
		// files are the other committed files.
		files []string
		// local are files that are not committed.
		local []string
		// want is in the error. Empty means that there is none.
		want []string
	}{
		{name: "skills directory", links: map[string]string{"ROOT": "../.claude/skills"}, files: []string{".claude/skills/my-skill/SKILL.md"}},
		{name: "skill", links: map[string]string{"ROOT/my-skill": "../../shared/it"}, files: []string{"shared/it/SKILL.md"}},
		{name: "file", links: map[string]string{"ROOT/my-skill/SKILL.md": "../../../prompt.md"}, files: []string{"prompt.md"}},
		{
			name:  "skill next to the skills directory",
			links: map[string]string{"ROOT/my-skill": "../shared/it"}, files: []string{"ROOT/../shared/it/SKILL.md"},
		},
		{
			name:  "file of another skill",
			links: map[string]string{"ROOT/my-skill/SKILL.md": "../other/SKILL.md"}, files: []string{"ROOT/other/SKILL.md"},
		},
		{
			name:  "chain with odd elements",
			links: map[string]string{"ROOT/my-skill": "../..//a/./b/", "a": "real", "real/b": "../shared"}, files: []string{"shared/SKILL.md"},
		},
		{
			name:  "names that git takes for patterns",
			links: map[string]string{"ROOT/my-skill": "../../:(top)[a]*"}, files: []string{":(top)[a]*/SKILL.md"},
		},
		{
			name: "broken file", links: map[string]string{"ROOT/my-skill/SKILL.md": "../../../gone.md"},
			want:     []string{`on origin/main the link "ROOT/my-skill/SKILL.md" leads to "../../../gone.md", where no file is committed`},
			unwanted: notCommitted,
		},
		{
			name: "broken skill", links: map[string]string{"ROOT/my-skill": "../../gone"},
			want: []string{`the link "ROOT/my-skill" leads to "../../gone", where no directory is committed`}, unwanted: notCommitted,
		},
		{
			name: "broken skills directory", links: map[string]string{"ROOT": "../gone/skills"},
			want: []string{`the link "ROOT" leads to "../gone/skills", where no directory is committed`}, unwanted: notCommitted,
		},
		{
			name: "broken link behind a link", links: map[string]string{"ROOT/my-skill": "../../a", "a": "gone"},
			want: []string{`the link "a" leads to "gone", where no directory is committed`}, unwanted: "ROOT/my-skill\"",
		},
		{
			name:  "missing behind a good link",
			links: map[string]string{"ROOT/my-skill": "../../a/gone", "a": "real"}, files: []string{"real/x"},
			want: []string{`the link "ROOT/my-skill" leads to "../../a/gone", where no directory is committed`},
		},
		{
			name: "file is a directory", links: map[string]string{"ROOT/my-skill/SKILL.md": "../../../real"}, files: []string{"real/x"},
			want: []string{`the link "ROOT/my-skill/SKILL.md" leads to "../../../real", where no file is committed`},
		},
		{
			name: "skill is a file", links: map[string]string{"ROOT/my-skill": "../../README.md"},
			want: []string{`the link "ROOT/my-skill" leads to "../../README.md", where no directory is committed`},
		},
		{
			name: "circle", links: map[string]string{"ROOT/my-skill": "../../a", "a": "b", "b": "a"},
			want: []string{"and the links go in a circle"},
		},
		{
			name: "no such skill in a good directory", links: map[string]string{"ROOT": "../.claude/skills"},
			files: []string{".claude/skills/other/SKILL.md"}, want: []string{"there is no my-skill/SKILL.md"}, unwanted: "the link",
		},
		{
			name: "absolute", links: map[string]string{"ROOT/my-skill": "/OUTSIDE"},
			want: []string{`the link "ROOT/my-skill" leads to "/OUTSIDE", ` + outside}, unwanted: notCommitted,
		},
		{
			name: "above the root", links: map[string]string{"ROOT": "../../elsewhere"},
			want: []string{`the link "ROOT" leads to "../../elsewhere", ` + outside}, unwanted: notCommitted,
		},
		{
			name: "above the root and back", links: map[string]string{"ROOT": "../../repo/shared"}, files: []string{"shared/my-skill/SKILL.md"},
			want: []string{`the link "ROOT" leads to "../../repo/shared", ` + outside}, unwanted: notCommitted,
		},
		{
			name: "target not pushed", links: map[string]string{"ROOT/my-skill": "../../shared"}, local: []string{"shared/SKILL.md"},
			want: []string{
				`the link "ROOT/my-skill" leads to "../../shared", where no directory is committed`,
				"ROOT/my-skill/SKILL.md " + notCommitted, "commit it and push it there",
			},
		},
	}

	for _, tt := range tests {
		for _, root := range repoSkillRoots() {
			t.Run(tt.name+" in "+root, func(t *testing.T) {
				tr := newTestRepo(t)
				t.Setenv("HOME", t.TempDir())

				external := t.TempDir()
				writeFile(t, "x", external, "SKILL.md")

				fill := strings.NewReplacer("ROOT", root, "/OUTSIDE", external).Replace

				for link, target := range tt.links {
					linkFile(t, tr.dir, fill(link), fill(target))
				}

				for _, file := range tt.files {
					writeFile(t, "x", tr.dir, fill(file))
				}

				pushAll(t, tr)

				for _, file := range tt.local {
					writeFile(t, "x", tr.dir, file)
				}

				err := tr.r.CheckSkill(t.Context(), "my-skill")

				if len(tt.want) == 0 {
					require.NoError(t, err)

					return
				}

				require.ErrorIs(t, err, ErrNoSkill)

				for _, want := range tt.want {
					require.ErrorContains(t, err, fill(want))
				}

				if tt.unwanted != "" {
					assert.NotContains(t, err.Error(), fill(tt.unwanted))
				}
			})
		}
	}
}

// A link that is not on the default branch is not in the worktrees, wherever it leads.
func TestRuntime_CheckSkill_LinkNotPushed(t *testing.T) {
	tr := newTestRepo(t)
	t.Setenv("HOME", t.TempDir())
	writeFile(t, "x", tr.dir, "shared", "SKILL.md")
	pushAll(t, tr)
	linkFile(t, tr.dir, ".kiro/skills/my-skill", "../../shared")

	check := func() {
		err := tr.r.CheckSkill(t.Context(), "my-skill")

		require.ErrorIs(t, err, ErrNoSkill)
		require.ErrorContains(t, err, ".kiro/skills/my-skill/SKILL.md is only in the checkout")
		assert.ErrorContains(t, err, "commit it and push it there")
	}

	check()
	gitIn(t, tr.dir, "add", "-A")
	gitIn(t, tr.dir, "commit", "-q", "-m", "link")
	check()
	gitIn(t, tr.dir, "push", "-q", "origin", "main")
	assert.NoError(t, tr.r.CheckSkill(t.Context(), "my-skill"))
}

// A bad link in one place does not hide a skill in another.
func TestRuntime_CheckSkill_BadLinkElsewhere(t *testing.T) {
	for _, target := range []string{"/elsewhere", "../gone"} {
		tr := newTestRepo(t)
		t.Setenv("HOME", t.TempDir())
		linkFile(t, tr.dir, ".kiro/skills", target)
		writeFile(t, "x", tr.dir, ".agents", "skills", "my-skill", "SKILL.md")
		pushAll(t, tr)

		assert.NoError(t, tr.r.CheckSkill(t.Context(), "my-skill"), target)
	}
}

// When git cannot read the default branch, the skill is not said to be missing there.
func TestRuntime_CheckSkill_UnreadableBranch(t *testing.T) {
	tr := newTestRepo(t)
	t.Setenv("HOME", t.TempDir())
	gitIn(t, tr.dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/gone")

	err := tr.r.CheckSkill(t.Context(), "my-skill")

	require.ErrorIs(t, err, ErrNoSkill)
	assert.ErrorContains(t, err, "the repository was not searched: git ls-tree")
}

// Without the default branch of origin only the user's skills can be looked at.
func TestRuntime_CheckSkill_NoDefaultBranch(t *testing.T) {
	tr := newTestRepo(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	gitIn(t, tr.dir, "remote", "set-head", "origin", "--delete")

	err := tr.r.CheckSkill(t.Context(), "my-skill")

	require.ErrorIs(t, err, ErrNoSkill)
	require.ErrorIs(t, err, ErrNoDefaultBranch)

	writeFile(t, "x", home, ".kiro", "skills", "my-skill", "SKILL.md")
	assert.NoError(t, tr.r.CheckSkill(t.Context(), "my-skill"))
}

func TestRuntime_CheckWorktrees(t *testing.T) {
	assert.NoError(t, newTestRepo(t).r.CheckWorktrees(t.Context()))
}

func TestRuntime_Billing(t *testing.T) {
	b, err := New(ExecRunner{}, t.TempDir(), t.TempDir(), Options{}).Billing(t.Context(), time.Now())

	require.NoError(t, err)
	assert.Equal(t, core.Billing{Reminder: "Reminder: Kiro workers use the credits of your Kiro plan."}, b)
}

// Without the default branch of origin no worker can start.
func TestRuntime_CheckWorktrees_NoDefaultBranch(t *testing.T) {
	tr := newTestRepo(t)
	gitIn(t, tr.dir, "remote", "set-head", "origin", "--delete")

	err := tr.r.CheckWorktrees(t.Context())

	require.ErrorIs(t, err, ErrNoDefaultBranch)
	assert.ErrorContains(t, err, "origin has no default branch here: run git remote set-head origin --auto")
}
