package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/engine"
	forge "github.com/ksysoev/muster/pkg/forge/github"
	"github.com/ksysoev/muster/pkg/runtime/kiro"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
	"github.com/ksysoev/muster/pkg/skills"
	"github.com/ksysoev/muster/pkg/store"
	"github.com/ksysoev/muster/pkg/tracker/github"
)

const (
	envPrefix = "MUSTER"

	minParallel, maxParallel       = 1, 5
	minUpdateEvery, maxUpdateEvery = 5, 30
	minIdleExit, maxIdleExit       = 0, 720

	defaultParallel       = 1
	defaultUpdateEvery    = 10
	defaultIdleExit       = 0
	defaultPermissionMode = "auto"
)

// Setting keys. They are the keys of the config file and, upper-cased with the MUSTER_ prefix, the environment variables.
const (
	keyMilestone      = "milestone"
	keyParallel       = "parallel"
	keyRounds         = "rounds"
	keyUpdateEvery    = "update_every"
	keyIdleExit       = "idle_exit"
	keyPermissionMode = "permission_mode"
	keyNoMerge        = "no_merge"
	keyNoTriage       = "no_triage"
	keyNotifyCommand  = "notify_command"
	keyAgent          = "agent"
	keyKiroTrustTools = "kiro_trust_tools"
	keyImplementSkill = "implement_skill"
	keyTriageSkill    = "triage_skill"
	// trustAllTools is the value of kiro_trust_tools that trusts every tool.
	trustAllTools = "all"
)

// permissionModes are the values accepted by --permission-mode.
var permissionModes = []string{"auto", "manual", "acceptEdits", "dontAsk"} //nolint:gochecknoglobals // a constant list, only read

// knownKeys are the keys a config file may hold.
//
//nolint:gochecknoglobals // a constant list, only read
var knownKeys = []string{
	keyMilestone, keyParallel, keyRounds, keyUpdateEvery, keyIdleExit, keyPermissionMode, keyNoMerge, keyNotifyCommand,
	keyAgent, keyKiroTrustTools, keyImplementSkill, keyTriageSkill, keyNoTriage,
}

var repoNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// runConfig is the validated configuration of "muster run".
type runConfig struct {
	// Rounds is the number of review rounds per issue, or nil to let the worker choose.
	Rounds *int
	// Repo is "owner/repo".
	Repo string
	// Milestone is a milestone title, or empty for no milestone filter. With Repo it is the run's runKey.
	Milestone string
	// RepoID and MilestoneNumber are what a rename keeps, filled in by runRun when GitHub tells them.
	RepoID         string
	PermissionMode string
	// Checkout is the main checkout that the run is bound to, filled in by runRun.
	Checkout string
	// NotifyCommand is the command run with a message when something needs the user. Empty means none.
	NotifyCommand string
	// Agent is the program that runs the workers, one of agentNames.
	Agent string
	// ImplementSkill is the skill that new workers follow, as skillSetting returns it: the name of an installed skill or
	// the absolute path of a file. Empty means the built-in one.
	ImplementSkill string
	// TriageSkill is the skill that a triage follows, in the form of ImplementSkill.
	TriageSkill string
	// KiroTrustTools are the tools that Kiro workers may use, nil to trust them all. Empty trusts none.
	KiroTrustTools []string
	// MilestoneNumber is the number of Milestone, 0 when unknown.
	MilestoneNumber int
	Parallel        int
	UpdateEvery     int
	IdleExit        int
	NoMerge         bool
	// NoTriage is true when the issues that wait for triage are left to the user.
	NoTriage bool
	// AgentSet is true when the agent was given by a flag, the environment or the config file, not by default.
	AgentSet bool
	// KiroTrustToolsSet is true when the tools of the Kiro workers were given by a flag, the environment or the
	// config file.
	KiroTrustToolsSet bool
	// ImplementSkillSet and TriageSkillSet are true when the skill was given in the same way, also as the built-in one,
	// which is empty like one that was not given.
	ImplementSkillSet bool
	TriageSkillSet    bool
}

// runLong is the help text of the "run" subcommand.
const runLong = "Work through a repository's backlog: start a Claude Code worker on every ready issue, up to --parallel at\n" +
	"once, each as a background session in its own git worktree, watch them and merge the pull requests they open.\n" +
	"A worker whose pull request is open makes room for the next issue.\n\n" +
	"A ready follow-up, an issue labelled follow-up whose body names the issue it came from, waits while that issue has a\n" +
	"worker or an open pull request in the run, also one that muster gave up on. It takes no slot meanwhile and starts in\n" +
	"the same run once the pull request is merged or closed, or the worker ended without one.\n\n" +
	"muster looks at the pull requests every minute and merges one when its checks passed (the required ones, or all\n" +
	"of them when none is required), no reviewer requests changes and GitHub does not block it: squashed, else with\n" +
	"a merge commit, else rebased, as the repository allows, at the commit that passed. Then it deletes the branch\n" +
	"on GitHub and starts the issues that the merge unblocks. A repository with a merge queue gets the request\n" +
	"once. A merge that fails is tried again every 10 minutes. A pull request that fails its checks, has conflicts,\n" +
	"is behind its base branch or has changes requested is reported and left to you; once it passes it is merged.\n" +
	"When no check is required, none is merged within 2 minutes of its last change, as more checks may come. One\n" +
	"that cannot be the worker's own, such as one that someone else opened, is reported and never merged.\n" +
	"With --no-merge muster merges nothing and waits for you to do it.\n\n" +
	"The backlog is read every 5 minutes and after each merge. The run ends when no worker is active, no issue is\n" +
	"ready, no follow-up waits and no pull request of the run waits to be merged or closed.\n" +
	"Its last line says why it ended and which issues are left.\n\n" +
	"Issues labelled needs-triage, such as the ones that workers file, are triaged first: one session of the agent that\n" +
	"can only read, beside the workers, judges all that wait. An issue that it accepts gets a comment with the reason,\n" +
	"loses the label and is started like any other in the same run. One that another open issue covers is closed as its\n" +
	"duplicate, after what only it says was added to the other as a comment. One that a person has to decide on gets a\n" +
	"comment with the question and the label needs-review instead, and so does one that it accepts but that someone\n" +
	"outside the project wrote, who is no owner, member or collaborator of the repository, a duplicate that adds\n" +
	"something to an issue that is already being worked on and, with --milestone, a duplicate of an issue that is not in\n" +
	"that milestone. The run does not end before that. An issue that got no usable verdict in 2 sessions is left to you.\n" +
	"When a session of Claude Code stops at a usage limit that resets within 6 hours, muster waits for the reset, says\n" +
	"until when, and tries again; at one that resets later or at a time that is not known, it leaves the issues to you.\n" +
	"With --no-triage muster starts no such session and writes nothing to the issues. --triage-skill replaces the skill\n" +
	"that the session follows, see below.\n\n" +
	"With --idle-exit the run does not end then but watches for new issues for that many minutes. One that can\n" +
	"start ends the wait, and the full time counts again once its work is done. An issue that waits for you does\n" +
	"not. Running the same command again goes on with the same wait.\n\n" +
	"After each read of the backlog muster prints what changed in it: \"new #n <status>\", \"changed #n <status>\",\n" +
	"\"gone #n\" for an issue that was closed or left the milestone, and \"gone #n <session>\" when a worker is still\n" +
	"on it. That worker keeps running. Other issues that had a worker are not mentioned.\n\n" +
	"When the worker's pull request is merged, or open with --no-merge, muster copies the worker's notes to\n" +
	"implement-issue/<n> in the git directory and removes the worker, session and worktree. A worker whose notes\n" +
	"cannot be kept, and one without such a pull request, is left in place.\n\n" +
	"Run it in a local clone of the repository. gh must be logged in. No skill has to be installed: muster brings\n" +
	"the one that the workers follow, writes it to muster/skills in the state directory ($XDG_STATE_HOME or\n" +
	"~/.local/state) and tells each worker to read it there, also when a skill for the same job is installed.\n" +
	"--implement-skill replaces it, see below.\n\n" +
	"The workers use your Claude subscription; when an API key, an auth token, Bedrock, Vertex or a Console login is\n" +
	"configured, which they would bill instead, muster asks first (--yes answers for you).\n\n" +
	"--agent names the program that runs the workers: claude, which is Claude Code, or kiro, which is Kiro CLI.\n" +
	"It is also set by MUSTER_AGENT or the agent key of the config file. A resumed run keeps the agent it was\n" +
	"started with and refuses another one; \"muster answer\" and \"muster status\" read it from the run's log.\n" +
	"A Kiro worker is a kiro-cli chat in non-interactive mode, detached, in a worktree at .muster/worktrees/<name>\n" +
	"from the default branch of origin, with its job directory in muster/kiro of the git directory. kiro-cli must be\n" +
	"logged in. It trusts every tool, or only those of --kiro-trust-tools (a list in the config file, else separated\n" +
	"by commas; set to nothing, it trusts none), and a tool that is not trusted is denied. The list needs fs_read,\n" +
	"or the worker cannot read the skill it is to follow. The run's log records the setting: a resumed run keeps it, and\n" +
	"one given on resume replaces it, which the run says. The value all, alone, trusts every tool: it is how\n" +
	"a resumed run goes back to all tools, and a tool named all is listed on its own as \"all,\". \"muster status\"\n" +
	"shows the setting. Answers and fixes are sent by resuming the worker's session for another turn\n" +
	"(kiro-cli chat --resume-id <id>), trusting the tools of this run's settings (muster answer: those the\n" +
	"worker was started with).\n\n" +
	"--implement-skill, MUSTER_IMPLEMENT_SKILL or the implement_skill key of the config file choose another skill for\n" +
	"the workers. A value that contains a path separator or ends in .md is the path of a skill or prompt file, from the\n" +
	"current directory when it is relative: each worker is told to read and follow it. Any other value is the name of\n" +
	"an installed skill, which the worker gets as /<name> <issue url> [rounds]. Claude Code finds it in\n" +
	"skills/<name>/SKILL.md of ~/.claude or $CLAUDE_CONFIG_DIR, or of .claude in the checkout; Kiro in ~/.kiro or\n" +
	"~/.agents, or in .kiro or .agents on the default branch of origin. A skill that is not there is refused before\n" +
	"anything starts. Whatever the skill, muster tells each worker what it reads back: where the notes go, how\n" +
	"result.md reports the pull request, and the QUESTION: line. The run's log records the setting: a resumed run\n" +
	"keeps it, and one given on resume is used for the next workers, which the run says. The value built-in is the\n" +
	"skill that muster brings: a resumed run goes back to it, and a new one uses it whatever the environment or the\n" +
	"config file name. An installed skill named built-in can be given by its path. \"muster status\" shows the setting.\n\n" +
	"--triage-skill, MUSTER_TRIAGE_SKILL or the triage_skill key choose the skill of the triage in the same way, with\n" +
	"the same checks, unless muster does not triage. The session is told to read the file, also that of an installed\n" +
	"skill, and runs no command that the skill has in it. Whatever the skill, muster tells the session which issues to\n" +
	"judge and where the facts are, and that it can only read and has to end with one JSON object:\n" +
	"  {\"verdicts\": [\n" +
	"    {\"issue\": 31, \"verdict\": \"accept\", \"reason\": \"...\"},\n" +
	"    {\"issue\": 32, \"verdict\": \"review\", \"question\": \"...\", \"reason\": \"...\"},\n" +
	"    {\"issue\": 33, \"verdict\": \"duplicate\", \"duplicate_of\": 12, \"reason\": \"...\", \"detail\": \"...\"}\n" +
	"  ]}\n" +
	"The detail may be left out. There are no other verdicts, and muster does nothing else than what they mean.\n\n" +
	"Ctrl-C stops muster only, the workers keep going. Running the same command again picks them up from the\n" +
	"run's event log. An issue that had a worker is never started again. A worktree left from an earlier run is\n" +
	"reported and not touched.\n\n" +
	"What needs you is printed once, and \"muster status\" lists it until it is settled: a worker that waits for a\n" +
	"permission, asks a question, waits in a dialog or is idle with no result, an issue labelled needs-review, or\n" +
	"needs-triage when muster does not triage it, an issue that its merged pull request did not close, a\n" +
	"pull request that GitHub dropped from its merge queue, and claude agents failing for 5 minutes.\n" +
	"Answer a question with \"muster answer <issue> <text>\".\n" +
	"muster never answers a permission prompt: claude attach <id>.\n\n" +
	"The repository is given as owner/repo or a GitHub URL. Without one, the origin remote of the current\n" +
	"directory is used. A run is identified by its repository and milestone; a milestone given by number is looked\n" +
	"up on GitHub through gh, so its number and its title name the same run.\n\n" +
	"Every option can also be set in the config file (--config, keys in snake_case such as update_every)\n" +
	"and in the environment (MUSTER_ plus the upper-cased key, such as MUSTER_UPDATE_EVERY).\n" +
	"Precedence: flag, environment, config file, default. The config file also holds notify_command, a program\n" +
	"and its arguments separated by spaces. It is run once, without a shell, for everything that needs you, with\n" +
	"the message as its last argument."

// newRunCommand creates the "run" subcommand.
func newRunCommand(flags *cmdFlags) *cobra.Command {
	var yes bool

	cmd := &cobra.Command{
		Use:   "run [owner/repo|URL]",
		Short: "Work through a repository's backlog",
		Long:  runLong,
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true

			if err := setup(flags); err != nil {
				return err
			}

			tracker := github.New(github.ExecRunner{})

			cfg, err := loadRunConfig(cmd.Context(), tracker, flags.ConfigPath, cmd.Flags(), args)
			if err != nil {
				return err
			}

			return runRun(cmd, tracker, cfg, &flags.intervals, yes)
		},
	}

	f := cmd.Flags()
	f.String(flagName(keyMilestone), "", "only work on issues of this milestone, title or number (default: no milestone filter)")
	f.Var(newIntText(defaultParallel), flagName(keyParallel),
		fmt.Sprintf("number of workers running at once (%d to %d)", minParallel, maxParallel))
	f.Var(newIntText(0), flagName(keyRounds),
		"review rounds per issue, a positive integer (default: the worker chooses by the size of the change)")
	f.Var(newIntText(defaultUpdateEvery), flagName(keyUpdateEvery),
		fmt.Sprintf("minutes between progress updates (%d to %d)", minUpdateEvery, maxUpdateEvery))
	f.Var(newIntText(defaultIdleExit), flagName(keyIdleExit),
		fmt.Sprintf("minutes to wait for new work once the queue is empty, 0 to finish at once (%d to %d, default 0)", minIdleExit, maxIdleExit))
	f.String(flagName(keyPermissionMode), defaultPermissionMode,
		fmt.Sprintf("permission mode of the workers (%s)", strings.Join(permissionModes, ", ")))
	f.String(flagName(keyAgent), defaultAgent,
		fmt.Sprintf("program that runs the workers (%s); a resumed run keeps the one it was started with", strings.Join(agentNames, ", ")))
	f.String(flagName(keyKiroTrustTools), "",
		"tools that kiro workers may use, separated by commas, empty for none (default: all tools), or all for every tool; "+
			"a resumed run keeps its own unless one is given")
	f.String(flagName(keyImplementSkill), "",
		"skill that the workers follow: the name of an installed skill, or the path of a skill or prompt file, with a path "+
			"separator or ending in .md, or built-in for the one muster brings (default: built-in); a resumed run keeps its own "+
			"unless one is given")
	f.String(flagName(keyTriageSkill), "",
		"skill that the triage follows, a name, a path or built-in as for --implement-skill (default: built-in); a resumed "+
			"run keeps its own unless one is given")
	f.Bool(flagName(keyNoMerge), false, "do not merge pull requests that pass (default: off, passing pull requests are merged)")
	f.Bool(flagName(keyNoTriage), false,
		"do not triage issues labelled needs-triage, leave them to you (default: off, a read-only session judges them)")
	f.BoolVarP(&yes, "yes", "y", false, "start without asking when the workers would bill metered usage")

	return cmd
}

// runRun runs the engine on the event log of the run that cfg names, once everything a run needs is checked. It prints
// the configuration once the agent, the tools of the Kiro workers and the skill are settled with the log.
func runRun(cmd *cobra.Command, tracker *github.Tracker, cfg *runConfig, every *intervals, yes bool) (err error) {
	ctx := cmd.Context()

	dir, err := findCheckout(ctx, cfg.Repo)
	if err != nil {
		return err
	}

	gitDir, err := gitCommonDir(ctx, dir)
	if err != nil {
		return err
	}

	stateHome, err := store.StateHome()
	if err != nil {
		return err
	}

	// Closed after the log, so that sending what is left keeps no other muster from the run.
	notify := newNotifier(ctx, cfg.NotifyCommand)
	defer func() { notify.close(ctx) }()

	loc, err := locateNamedRun(ctx, cmd.OutOrStdout(), tracker, stateHome, cfg)
	if err != nil {
		return err
	}

	// Another clone is refused before the log is opened, which takes its lock and may repair its end.
	runDir := loc.Dir

	if err := checkBound(ctx, dir, cfg.Repo, recordedCheckout(runDir)); err != nil {
		return err
	}

	// The log is opened before the checks, so that a second muster on the same run fails at once.

	log, err := store.Open(runDir, systemClock{})
	if err != nil {
		return fmt.Errorf("failed to open the run's event log: %w", err)
	}

	defer func() { err = errors.Join(err, log.Close()) }()

	state, err := loggedState(ctx, log)
	if err != nil {
		return err
	}

	movedFrom, changes, err := settleWithLog(ctx, cmd.OutOrStdout(), tracker, cfg, dir, &state.Run)
	if err != nil {
		return err
	}

	skill, triage, err := prepareSkills(cfg, tracker, stateHome, runDir)
	if err != nil {
		return err
	}

	agent, err := newAgent(cfg.Agent, dir, gitDir, skill, kiro.Options{TrustTools: cfg.KiroTrustTools})
	if err != nil {
		return err
	}

	if err := checkStart(cmd, tracker, agent.runtime, []string{skill.Name, triage.skill}, yes, !state.Run.Started); err != nil {
		return err
	}

	if movedFrom != "" {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "The run moved from %s, which is gone or no longer a clone of %s, to %s.\n",
			cleanText(movedFrom), cfg.Repo, dir)
	}

	_, _ = fmt.Fprint(cmd.OutOrStdout(), changes, skillTrustWarning(cfg))

	report := &reporter{
		w: cmd.OutOrStdout(), notifier: notify, hints: agent.hints, jobNotes: agent.jobNotes, jobsDir: agent.jobsDir,
	}

	return report.follow(ctx, cfg, engine.New(engine.Config{
		Store: log, Tracker: tracker, Forge: forge.New(github.ExecRunner{}), Runtime: agent.runtime, Hints: agent.hints, OnEvent: report.event,
		OnBatch: report.batch, Advisor: triage.advisor, TriageTracker: triage.tracker,
		Answers: store.NewAnswerBox(runDir), AnswerInterval: every.answers,
		PollInterval: every.workers, PullRequestInterval: every.pullRequests, BacklogInterval: every.backlog,
	}))
}

// prepareSkills writes the skills that muster brings and the run of cfg needs below stateHome, and returns the one that new
// workers follow and what the triage needs. runDir is the directory of the run.
func prepareSkills(cfg *runConfig, tracker *github.Tracker, stateHome, runDir string) (workfiles.Skill, triagePorts, error) {
	skill, err := preparedSkill(keyImplementSkill, cfg.ImplementSkill, stateHome, skills.InstallImplement)
	if err != nil {
		return workfiles.Skill{}, triagePorts{}, err
	}

	triage, err := newTriage(cfg, tracker, stateHome, runDir)

	return skill, triage, err
}

// locateNamedRun returns where the run that cfg names is recorded under stateHome and fills in what a rename keeps in
// cfg. It says on out when the run goes on under an earlier name.
func locateNamedRun(ctx context.Context, out io.Writer, tracker *github.Tracker, stateHome string, cfg *runConfig) (runLocation, error) {
	// A run that was renamed on GitHub is found under its old name and goes on there.
	key := runKey{Repo: cfg.Repo, Milestone: cfg.Milestone}

	loc, err := locateRun(ctx, tracker, stateHome, key)
	if err != nil {
		return runLocation{}, err
	}

	loc.announce(out, key)

	// What a rename keeps is recorded, so that the run is found, and its backlog read, after one.
	if loc.RepoID == "" && loc.LookupErr == nil {
		_ = loc.identify(ctx, tracker, key)
	}

	if loc.LookupErr != nil {
		slog.Warn("Could not read the repository or milestone ID, a renamed run is not found and the log does not record them",
			slog.Any("error", loc.LookupErr))
	}

	cfg.RepoID, cfg.MilestoneNumber = loc.RepoID, loc.MilestoneNumber

	return loc, nil
}

// settleWithLog settles cfg with run, what the log of the run recorded before, for a run in the checkout dir, and
// prints it on out. movedFrom is the checkout that the run was moved from, empty when it was not, and changes what
// to tell the user about the tools of the Kiro workers and the skill once the run goes on.
func settleWithLog(
	ctx context.Context, out io.Writer, tracker *github.Tracker, cfg *runConfig, dir string, run *core.Run,
) (movedFrom, changes string, err error) {
	cfg.keepRecordedIDs(&run.Config)

	// A recorded milestone number wins over the title: when another milestone has the run's title now, the run keeps
	// following the one it recorded.
	keepRecordedMilestone(ctx, out, tracker, cfg, run.Config.MilestoneNumber)

	// A run belongs to the checkout it was started in. Nothing is recorded before this is settled.
	cfg.Checkout, movedFrom, err = bindCheckout(ctx, dir, cfg.Repo, run.Config.Checkout)
	if err != nil {
		return "", "", err
	}

	// A run keeps the agent it was started with, which the log records.
	if cfg.Agent, err = resumedAgent(out, cfg, run); err != nil {
		return "", "", err
	}

	// It keeps the tools its Kiro workers may use too, unless others are given now. The caller says that they
	// change once the checks have passed: until then nothing changes.
	cfg.KiroTrustTools, changes = resumedTrust(cfg, run)

	// The same goes for the skills of the next workers and of the triage.
	changes += resumeSkills(cfg, run, movedFrom)

	// The configuration is printed once the log has had its say, so that it shows what the run goes on with.
	printRunConfig(out, cfg)

	return movedFrom, changes, nil
}

// checkStart makes the checks that a run needs before anything is started, and asks about metered usage unless yes
// agrees to it. installed are the names of the installed skills that the run uses, empty for one that is a file. newRun
// tells whether the run is a new one.
func checkStart(cmd *cobra.Command, tracker *github.Tracker, runtime workerRuntime, installed []string, yes, newRun bool) error {
	ctx := cmd.Context()

	if err := preflight(ctx, tracker, runtime, installed); err != nil {
		return notStarted(ctx, err)
	}

	billing := billingCheck{
		source: runtime, in: cmd.InOrStdin(), out: cmd.ErrOrStderr(), now: systemClock{}.Now(),
		yes: yes, newRun: newRun,
	}
	if err := billing.run(ctx); err != nil {
		return notStarted(ctx, err)
	}

	return nil
}

// loggedState returns the state of the run as log has it.
func loggedState(ctx context.Context, log *store.Log) (core.State, error) {
	events, err := log.ReadFrom(ctx, 0)
	if err != nil {
		return core.State{}, fmt.Errorf("failed to read the run's event log: %w", err)
	}

	state, err := replay(events)
	if err != nil {
		return core.State{}, fmt.Errorf("failed to replay the run's event log: %w", err)
	}

	return state, nil
}

// keepRecordedIDs fills in what a rename keeps from recorded, the configuration in the run's log, where the lookup on
// GitHub failed.
func (c *runConfig) keepRecordedIDs(recorded *core.RunConfig) {
	if c.RepoID == "" {
		c.RepoID = recorded.RepoID
	}

	if c.MilestoneNumber == 0 && c.Milestone != "" {
		c.MilestoneNumber = recorded.MilestoneNumber
	}
}

// errInterrupted is returned when the user interrupts the checks before a run.
var errInterrupted = errors.New("interrupted, nothing was started")

// notStarted returns err, or errInterrupted when ctx is canceled: checks that were cut short say nothing then.
func notStarted(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return errInterrupted
	}

	return err
}

// authChecker checks the login to the tracker.
type authChecker interface {
	// CheckAuth returns an error that says what to do unless the login works.
	CheckAuth(ctx context.Context) error
}

// preflightChecker checks what the workers need.
type preflightChecker interface {
	// CheckAgents returns an error when workers could not be watched.
	CheckAgents(ctx context.Context) error
	// CheckWorktrees returns an error when the worktrees of the workers could not be made where muster looks for them.
	CheckWorktrees(ctx context.Context) error
	// CheckSkill returns an error that names the places searched when the agent has no installed skill called name.
	CheckSkill(ctx context.Context, name string) error
}

// preflight runs every check a run needs before anything is started and returns all failures together, so that they
// can be fixed in one go. installed are the names of the installed skills that the run uses, empty for none.
func preflight(ctx context.Context, auth authChecker, rt preflightChecker, installed []string) error {
	errs := []error{rt.CheckAgents(ctx), auth.CheckAuth(ctx), rt.CheckWorktrees(ctx)}

	for i, name := range installed {
		if name != "" && !slices.Contains(installed[:i], name) {
			errs = append(errs, rt.CheckSkill(ctx, name))
		}
	}

	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("startup checks failed, nothing was started:\n%w", err)
	}

	return nil
}

// core returns the configuration as it is recorded in the run's log. The tools of the Kiro workers are recorded only
// when they are set: as a list of their own, empty when no tool is trusted.
func (c *runConfig) core() core.RunConfig {
	var trust *[]string

	if c.KiroTrustTools != nil {
		tools := append([]string{}, c.KiroTrustTools...)
		trust = &tools
	}

	return core.RunConfig{
		Rounds: c.Rounds, Repo: c.Repo, Milestone: c.Milestone, RepoID: c.RepoID, MilestoneNumber: c.MilestoneNumber,
		PermissionMode: c.PermissionMode, Checkout: c.Checkout, Agent: c.Agent, KiroTrustTools: trust,
		ImplementSkill: c.ImplementSkill, TriageSkill: c.TriageSkill,
		Parallel: c.Parallel, UpdateEvery: c.UpdateEvery, IdleExit: c.IdleExit, NoMerge: c.NoMerge, Triage: !c.NoTriage,
	}
}

// flagName returns the command-line flag for a setting key.
func flagName(key string) string {
	return strings.ReplaceAll(key, "_", "-")
}

// loadRunConfig resolves the settings of "muster run" from flags, environment, the config file at configPath
// (skipped when empty) and defaults, in that order of precedence, and validates them.
// args holds the positional arguments; at most one is expected, the repository. The repository and the milestone are
// resolved by resolveRunKey, with titler, once every other setting is valid.
// Unknown keys in the config file are logged as warnings.
// It returns an error if the file cannot be read, a setting is invalid or the repository or milestone is not found.
func loadRunConfig(ctx context.Context, titler milestoneTitler, configPath string, flagSet *pflag.FlagSet,
	args []string,
) (*runConfig, error) {
	v, err := loadSettings(configPath, flagSet)
	if err != nil {
		return nil, err
	}

	cfg, err := buildRunConfig(v)
	if err != nil {
		return nil, err
	}

	key, err := resolveRunKey(ctx, titler, args, v.GetString(keyMilestone))
	if err != nil {
		return nil, err
	}

	cfg.Repo, cfg.Milestone = key.Repo, key.Milestone

	return cfg, nil
}

// loadSettings returns the settings of the config file at configPath (skipped when empty), overridden by the
// environment and then by the flags of flagSet that are set. Settings without a flag in flagSet come from the
// environment and the file only. Unknown keys in the config file are logged as warnings.
// It returns an error if the file cannot be read.
func loadSettings(configPath string, flagSet *pflag.FlagSet) (*viper.Viper, error) {
	v := viper.New()

	if configPath != "" {
		v.SetConfigFile(configPath)

		if err := v.ReadInConfig(); err != nil {
			return nil, fmt.Errorf("failed to read config: %w", err)
		}

		warnUnknownKeys(v.AllKeys(), configPath)
	}

	v.SetEnvPrefix(envPrefix)
	v.AutomaticEnv()

	setEmpty(v, flagSet, keyKiroTrustTools, []string{})
	setEmpty(v, flagSet, keyImplementSkill, "")
	setEmpty(v, flagSet, keyTriageSkill, "")

	for _, key := range knownKeys {
		if flag := flagSet.Lookup(flagName(key)); flag != nil {
			if err := v.BindPFlag(key, flag); err != nil {
				return nil, fmt.Errorf("failed to bind flag %s: %w", flag.Name, err)
			}
		}
	}

	return v, nil
}

// setEmpty gives the setting key the value empty when it is set to nothing, which viper takes for a setting that is not
// set: by an environment variable that is set but empty, unless a flag is set, or by a key of the config file with no
// value (null). An empty setting is never mistaken for a default then, such as trusting every tool.
func setEmpty(v *viper.Viper, flagSet *pflag.FlagSet, key string, empty any) {
	if flag := flagSet.Lookup(flagName(key)); flag != nil && flag.Changed {
		return
	}

	if raw, ok := os.LookupEnv(envPrefix + "_" + strings.ToUpper(key)); ok && raw == "" {
		v.Set(key, empty)

		return
	}

	// Before the flags are bound, the keys of viper are those of the config file, null ones too.
	if v.Get(key) == nil && slices.Contains(v.AllKeys(), key) {
		v.SetDefault(key, empty)
	}
}

// warnUnknownKeys logs a warning for every key that is not a setting of "muster run".
func warnUnknownKeys(keys []string, path string) {
	for _, key := range keys {
		if !slices.Contains(knownKeys, key) {
			slog.Warn("Unknown key in config file", slog.String("key", key), slog.String("file", path))
		}
	}
}

// buildRunConfig reads and validates every setting from v except the milestone, which is resolved with the repository.
func buildRunConfig(v *viper.Viper) (*runConfig, error) {
	cfg := &runConfig{NotifyCommand: strings.TrimSpace(v.GetString(keyNotifyCommand))}

	var err error

	if cfg.Parallel, err = intSetting(v, keyParallel, minParallel, maxParallel); err != nil {
		return nil, err
	}

	if cfg.UpdateEvery, err = intSetting(v, keyUpdateEvery, minUpdateEvery, maxUpdateEvery); err != nil {
		return nil, err
	}

	if cfg.IdleExit, err = intSetting(v, keyIdleExit, minIdleExit, maxIdleExit); err != nil {
		return nil, err
	}

	if v.IsSet(keyRounds) {
		rounds, err := intSetting(v, keyRounds, 1, 0)
		if err != nil {
			return nil, err
		}

		cfg.Rounds = &rounds
	}

	cfg.PermissionMode = strings.TrimSpace(v.GetString(keyPermissionMode))
	if !slices.Contains(permissionModes, cfg.PermissionMode) {
		return nil, fmt.Errorf("invalid permission_mode %q: must be one of %s",
			cfg.PermissionMode, strings.Join(permissionModes, ", "))
	}

	cfg.Agent, cfg.AgentSet = defaultAgent, v.IsSet(keyAgent)
	if cfg.AgentSet {
		if cfg.Agent, err = validateAgent(v.GetString(keyAgent)); err != nil {
			return nil, err
		}
	}

	if v.IsSet(keyKiroTrustTools) {
		cfg.KiroTrustToolsSet = true
		cfg.KiroTrustTools = trustSetting(v.Get(keyKiroTrustTools))
	}

	if cfg.NoMerge, err = boolSetting(v, keyNoMerge); err != nil {
		return nil, err
	}

	if cfg.NoTriage, err = boolSetting(v, keyNoTriage); err != nil {
		return nil, err
	}

	if err := cfg.readSkills(v); err != nil {
		return nil, err
	}

	return cfg, nil
}

// readSkills reads the settings that choose skills from v. The triage skill is not checked when c turns triage off: a
// value that is not valid counts as not given then.
func (c *runConfig) readSkills(v *viper.Viper) error {
	var err error

	if v.IsSet(keyImplementSkill) {
		if c.ImplementSkill, err = skillSetting(keyImplementSkill, v.GetString(keyImplementSkill)); err != nil {
			return err
		}

		c.ImplementSkillSet = true
	}

	if v.IsSet(keyTriageSkill) {
		if c.TriageSkill, err = skillSetting(keyTriageSkill, v.GetString(keyTriageSkill)); err != nil && !c.NoTriage {
			return err
		}

		c.TriageSkillSet = err == nil
	}

	return nil
}

// boolSetting reads key as true or false. A setting that is empty is false.
func boolSetting(v *viper.Viper, key string) (bool, error) {
	raw := strings.TrimSpace(v.GetString(key))
	if raw == "" {
		return false, nil
	}

	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("invalid %s %q: must be true or false", key, raw)
	}

	return value, nil
}

// listSetting returns the items of a setting that is a list: a list of the config file, or a string of items
// separated by commas, as the environment gives it. Items are trimmed and blank ones dropped. The result is never nil,
// so that a setting that is set to nothing is told from one that is not set.
func listSetting(raw any) []string {
	var items []string

	switch value := raw.(type) {
	case []any:
		for _, item := range value {
			items = append(items, fmt.Sprint(item))
		}
	case []string:
		items = value
	case nil:
	default:
		items = strings.Split(fmt.Sprint(value), ",")
	}

	list := []string{}

	for _, item := range items {
		if item = strings.TrimSpace(item); item != "" {
			list = append(list, item)
		}
	}

	return list
}

// trustSetting returns the tools that the kiro_trust_tools setting names: nil to trust them all, when the setting is
// "all" alone, and else the list as listSetting reads it, empty to trust none.
func trustSetting(raw any) []string {
	if isTrustAll(raw) {
		return nil
	}

	return listSetting(raw)
}

// isTrustAll reports whether raw, the kiro_trust_tools setting as it was given, is "all" alone: a string that is
// "all" once the spaces around it are trimmed, or a list of exactly one item that is. "all" is told by its exact
// spelling, as a tool's name is. The value is looked at before blank items are dropped, so "all," and a list of
// "all" and an empty item are lists, in which "all" is a tool's name like the others.
func isTrustAll(raw any) bool {
	switch value := raw.(type) {
	case nil:
		return false
	case []any:
		return len(value) == 1 && strings.TrimSpace(fmt.Sprint(value[0])) == trustAllTools
	case []string:
		return len(value) == 1 && strings.TrimSpace(value[0]) == trustAllTools
	default:
		return strings.TrimSpace(fmt.Sprint(value)) == trustAllTools
	}
}

// intSetting reads key as a whole number and checks it is at least lo and, when hi is not below lo, at most hi.
// Values like "2.5" or "abc" are rejected, nothing is rounded or clamped.
func intSetting(v *viper.Viper, key string, lo, hi int) (int, error) {
	raw := strings.TrimSpace(v.GetString(key))

	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid %s %q: %s", key, raw, rangeText(lo, hi))
	}

	if n < lo || (hi >= lo && n > hi) {
		return 0, fmt.Errorf("invalid %s %d: %s", key, n, rangeText(lo, hi))
	}

	return n, nil
}

// rangeText describes the accepted whole numbers; hi below lo means no upper bound.
func rangeText(lo, hi int) string {
	if hi < lo {
		return fmt.Sprintf("must be a whole number of at least %d", lo)
	}

	return fmt.Sprintf("must be a whole number from %d to %d", lo, hi)
}

// parseRepo accepts "owner/repo" or a GitHub URL such as https://github.com/owner/repo(.git)
// and returns "owner/repo". It returns an error for anything else.
func parseRepo(s string) (string, error) {
	s = strings.TrimSpace(s)
	path := s

	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || !strings.EqualFold(u.Hostname(), "github.com") {
			return "", fmt.Errorf("invalid repository %q: a URL must look like https://github.com/owner/repo", s)
		}

		path = strings.Trim(u.Path, "/")
	}

	parts := strings.Split(strings.TrimSuffix(path, ".git"), "/")
	if len(parts) < 2 || (len(parts) > 2 && !strings.Contains(s, "://")) {
		return "", fmt.Errorf("invalid repository %q: must be owner/repo or a GitHub URL", s)
	}

	owner, name := parts[0], parts[1]
	if !validRepoName(owner) || !validRepoName(name) {
		return "", fmt.Errorf("invalid repository %q: must be owner/repo or a GitHub URL", s)
	}

	return owner + "/" + name, nil
}

// validRepoName reports whether s can be a GitHub owner or repository name.
// "." and ".." match the character set but are path elements, never names.
func validRepoName(s string) bool {
	return s != "." && s != ".." && repoNamePattern.MatchString(s)
}

// intText is a flag that holds an integer as text. Parsing is left to intSetting, so a value
// that is not a whole number gets the same message naming the valid range as one from the
// environment or the config file.
type intText string

func newIntText(def int) *intText {
	t := intText(strconv.Itoa(def))

	return &t
}

func (t *intText) String() string { return string(*t) }

func (t *intText) Set(s string) error {
	*t = intText(s)

	return nil
}

// Type is not "int": viper converts flags of that type itself and would turn bad text into 0.
func (*intText) Type() string { return "number" }

// printRunConfig writes the resolved configuration to w, one setting per line.
func printRunConfig(w io.Writer, cfg *runConfig) {
	rounds := "(chosen by the worker)"
	if cfg.Rounds != nil {
		rounds = strconv.Itoa(*cfg.Rounds)
	}

	_, _ = fmt.Fprintf(w, "repo: %s\n", cfg.Repo)
	_, _ = fmt.Fprintf(w, "milestone: %s\n", cleanText(orNone(cfg.Milestone)))
	_, _ = fmt.Fprintf(w, "parallel: %d\n", cfg.Parallel)
	_, _ = fmt.Fprintf(w, "rounds: %s\n", rounds)
	_, _ = fmt.Fprintf(w, "update_every: %d\n", cfg.UpdateEvery)
	_, _ = fmt.Fprintf(w, "idle_exit: %d\n", cfg.IdleExit)
	_, _ = fmt.Fprintf(w, "permission_mode: %s\n", cfg.PermissionMode)
	_, _ = fmt.Fprintf(w, "agent: %s\n", cfg.Agent)

	if cfg.Agent == agentKiro {
		_, _ = fmt.Fprintf(w, "kiro_trust_tools: %s\n", trustText(cfg.KiroTrustTools))
	}

	_, _ = fmt.Fprintf(w, "implement_skill: %s\n", skillText(cfg.ImplementSkill))
	_, _ = fmt.Fprintf(w, "triage_skill: %s\n", skillText(cfg.TriageSkill))
	_, _ = fmt.Fprintf(w, "no_merge: %t\n", cfg.NoMerge)
	_, _ = fmt.Fprintf(w, "no_triage: %t\n", cfg.NoTriage)
	// The command may embed a token or webhook URL, so only say whether it is set.
	notify := "(none)"
	if cfg.NotifyCommand != "" {
		notify = "(set)"
	}

	_, _ = fmt.Fprintf(w, "notify_command: %s\n", notify)
}

// trustText describes the tools that Kiro workers may use.
func trustText(tools []string) string {
	if tools == nil {
		return "(all)"
	}

	return orNone(cleanText(strings.Join(tools, ",")))
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}

	return s
}

// milestoneByNumber finds the current title of a milestone by its number.
type milestoneByNumber interface {
	// MilestoneTitleByNumber returns the title of the milestone numbered number in repo, or an error wrapping
	// github.ErrMilestoneNotFound when there is none.
	MilestoneTitleByNumber(ctx context.Context, repo string, number int) (string, error)
}

// keepRecordedMilestone makes cfg follow the milestone numbered recorded, which the run's log holds, when the
// milestone that cfg.MilestoneNumber names (the one titled like the run now) is another one. It then says so on w, in
// one line naming both. Nothing changes without a recorded number, when it equals cfg.MilestoneNumber, when no
// milestone has it any more (the title is matched, as before), or when GitHub cannot be asked.
func keepRecordedMilestone(ctx context.Context, w io.Writer, finder milestoneByNumber, cfg *runConfig, recorded int) {
	if cfg.Milestone == "" || recorded == 0 || cfg.MilestoneNumber == recorded {
		return
	}

	if cfg.MilestoneNumber == 0 {
		// The title matches no milestone, or the lookup failed: the recorded number is what is left.
		cfg.MilestoneNumber = recorded

		return
	}

	title, err := finder.MilestoneTitleByNumber(ctx, cfg.Repo, recorded)
	if errors.Is(err, github.ErrMilestoneNotFound) {
		return
	}

	titled := cfg.MilestoneNumber
	cfg.MilestoneNumber = recorded

	if err != nil {
		slog.Warn("Could not read the title of the recorded milestone", slog.Any("error", err))

		return
	}

	_, _ = fmt.Fprintf(w,
		"Warning: the run follows milestone #%d, now titled %q. Another milestone, #%d, now has the title %q and is not used.\n",
		recorded, cleanText(title), titled, cleanText(cfg.Milestone))
}
