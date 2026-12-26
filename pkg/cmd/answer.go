package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/engine"
	"github.com/ksysoev/muster/pkg/runtime/kiro"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
	"github.com/ksysoev/muster/pkg/store"
	"github.com/ksysoev/muster/pkg/tracker/github"
)

// maxAnswer is the most bytes of an answer. It becomes an argument of the agent's program, which an operating system limits.
const maxAnswer = 100_000

// The times of waiting for a running muster run to send an answer. An answerer has its own.
const (
	// defaultAnswerPoll is the time between two looks at the log.
	defaultAnswerPoll = 250 * time.Millisecond
	// defaultAnswerPatience is how long to wait. A run that is starting a worker takes no answer for up to two minutes.
	defaultAnswerPatience = 5 * time.Minute
)

// newAnswerCommand creates the "answer" subcommand.
func newAnswerCommand(flags *cmdFlags) *cobra.Command {
	var (
		repo string
		yes  bool
	)

	cmd := &cobra.Command{
		Use:   "answer <issue> [text]",
		Short: "Answer the question of a worker",
		Long: "Answer the question that the worker of an issue asks. \"muster status\" lists the open questions.\n\n" +
			"The text is the second argument; without it, or when it is \"-\", it is read from standard input.\n\n" +
			"Only a question in plain text can be answered, and only once; when nothing could be sent, this command says so\n" +
			"and you can run it again. muster never answers a permission prompt or\n" +
			"a dialog: open the session with claude attach <id> for those.\n\n" +
			"While \"muster run\" is working on the run, it is handed the answer and sends it. Otherwise this command sends\n" +
			"it and must be started in a local clone of the repository. An answer that may not have arrived is recorded,\n" +
			"and the text to paste after claude attach <id> is printed; the exit status is not 0 then. The worker keeps its\n" +
			"place in the run until you do that or give it up with claude rm <id>.\n\n" +
			"Before this command sends an answer itself, it checks who pays, like \"muster run\": when the worker would bill an\n" +
			"API key it asks first. It cannot ask when the answer is read from standard input, so pass --yes then.\n\n" +
			"The run is identified by its repository and milestone, like in \"muster status\": --repo, or else the origin\n" +
			"remote of the current directory, and --milestone, MUSTER_MILESTONE or the config file.",
		Example: "  muster answer 12 \"Use option A\"\n  muster answer 12 < answer.md",
		Args:    cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true

			if err := setup(flags); err != nil {
				return err
			}

			return runAnswer(cmd, flags, repo, yes, args)
		},
	}

	cmd.Flags().StringVar(&repo, "repo", "",
		"the repository, owner/repo or a GitHub URL (default: the origin remote of the current directory)")
	cmd.Flags().String(flagName(keyMilestone), "", "the milestone of the run, title or number (default: the run without a milestone filter)")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "send without asking when the worker would bill metered usage")

	return cmd
}

// runAnswer gives the answer in args, or on standard input, to the worker of the issue in args and prints how that went.
// yes agrees to bill metered usage.
func runAnswer(cmd *cobra.Command, flags *cmdFlags, repo string, yes bool, args []string) error {
	ctx := cmd.Context()

	issue, err := strconv.Atoi(strings.TrimPrefix(args[0], "#"))
	if err != nil || issue <= 0 {
		return fmt.Errorf("invalid issue %q: must be an issue number", args[0])
	}

	a, err := openAnswerer(cmd, flags.ConfigPath, repo)
	if err != nil {
		return err
	}

	a.yes = yes
	a.poll = cmp.Or(flags.intervals.answerPoll, a.poll)

	if !fromInput(args[1:]) {
		a.in = cmd.InOrStdin()
	}

	// What the user saw when they wrote the answer, so it is read before they type one.
	state, err := a.question(ctx, issue)
	if err != nil {
		return err
	}

	text, err := answerText(ctx, cmd.InOrStdin(), cmd.ErrOrStderr(), args[1:])
	if err != nil {
		return err
	}

	r := core.AnswerRequest{ID: store.NewRequestID(time.Now()), Issue: issue, Text: text}
	if item, ok := core.OpenQuestion(&state, issue); ok {
		r.Item = item.ID
	}

	w := state.Workers[issue]

	return a.printOutcome(cmd.OutOrStdout(), &w, text, cleanError(a.give(ctx, &r)))
}

// openAnswerer returns the answerer of the run that repo and the milestone setting name, once it is known that the
// current directory is not another clone than the one the run belongs to.
func openAnswerer(cmd *cobra.Command, configPath, repo string) (*answerer, error) {
	ctx := cmd.Context()

	v, err := loadSettings(configPath, cmd.Flags())
	if err != nil {
		return nil, err
	}

	var repoArgs []string
	if repo != "" {
		repoArgs = []string{repo}
	}

	tracker := github.New(github.ExecRunner{})

	key, err := resolveRunKey(ctx, tracker, repoArgs, v.GetString(keyMilestone))
	if err != nil {
		return nil, err
	}

	stateHome, err := store.StateHome()
	if err != nil {
		return nil, err
	}

	loc, err := locateRun(ctx, tracker, stateHome, key)
	if err != nil {
		return nil, err
	}

	loc.announce(cmd.ErrOrStderr(), key)

	a := newAnswerer(key, loc.Dir, cmd.ErrOrStderr())

	// Outside a clone the answer can still be handed to a running muster, which has the checkout.
	if dir, err := findCheckout(ctx, key.Repo); err == nil {
		started, err := a.load()
		if err != nil {
			return nil, err
		}

		if err := checkBound(ctx, dir, key.Repo, started.Run.Config.Checkout); err != nil {
			return nil, err
		}
	}

	return a, nil
}

// fromInput reports whether the answer in args is to be read from standard input.
func fromInput(args []string) bool { return len(args) == 0 || args[0] == "-" }

// answerText returns the answer: the argument in args or, when there is none or it is "-", what in holds. The user is
// told on out when they have to type it. Canceling ctx ends the wait for in.
func answerText(ctx context.Context, in io.Reader, out io.Writer, args []string) (string, error) {
	var text string

	if fromInput(args) {
		var err error
		if text, err = readAnswer(ctx, in, out); err != nil {
			return "", err
		}
	} else {
		text = args[0]
	}

	if len(text) > maxAnswer {
		return "", fmt.Errorf("the answer is too long: at most %d bytes", maxAnswer)
	}

	if strings.ContainsRune(text, 0) {
		return "", errors.New("the answer is not text: it has a zero byte")
	}

	text = strings.TrimSpace(text)
	if text == "" {
		return "", errors.New("the answer is empty")
	}

	return text, nil
}

// readAnswer returns what in holds, up to one byte more than an answer may have. The user is told on out when they have
// to type it. Canceling ctx ends the wait for in.
func readAnswer(ctx context.Context, in io.Reader, out io.Writer) (string, error) {
	if f, ok := in.(*os.File); ok {
		if info, err := f.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
			_, _ = fmt.Fprintln(out, "Type the answer and end it with Ctrl-D on a line of its own:")
		}
	}

	type input struct {
		err  error
		data []byte
	}

	read := make(chan input, 1)

	go func() {
		data, err := io.ReadAll(io.LimitReader(in, maxAnswer+1))
		read <- input{data: data, err: err}
	}()

	select {
	case <-ctx.Done():
		return "", errors.New("interrupted, no answer was sent")
	case r := <-read:
		if r.err != nil {
			return "", fmt.Errorf("failed to read the answer: %w", r.err)
		}

		return string(r.data), nil
	}
}

// answerer gives answers to the workers of one run.
type answerer struct {
	out io.Writer
	// in is where the user agrees to bill metered usage, nil when the answer took all of it.
	in io.Reader
	// hints are the commands the user is told to type, those of the run's agent once question has read the log.
	hints core.Hints
	box   *store.AnswerBox
	// direct gives the answer in this process. It returns a *store.LockedError when another one has the log open.
	direct func(ctx context.Context, r *core.AnswerRequest) error
	// inUse reports whether a process has the log open.
	inUse func(dir string) (bool, error)
	dir   string
	// agent is the program that runs the workers, as the log records it.
	agent string
	key   runKey
	// poll is the time between two looks at the log of a running muster, and patience how long to wait for it.
	poll     time.Duration
	patience time.Duration
	// yes agrees to bill metered usage without asking.
	yes bool
}

// newAnswerer returns the answerer of the run key in the run directory dir. It says on out when it has to wait.
func newAnswerer(key runKey, dir string, out io.Writer) *answerer {
	a := &answerer{
		key: key, dir: dir, out: out, box: store.NewAnswerBox(dir), inUse: store.InUse,
		poll: defaultAnswerPoll, patience: defaultAnswerPatience,
	}
	a.direct = a.send

	return a
}

// printOutcome prints on out how giving the answer text to the worker w went, where err is the error of that, and
// returns err. An error other than a *engine.NotDeliveredError is left to the caller to print.
func (a *answerer) printOutcome(out io.Writer, w *core.Worker, text string, err error) error {
	var failed *engine.NotDeliveredError

	switch {
	case errors.As(err, &failed):
		_, _ = fmt.Fprintf(out, "The answer to #%d is recorded but was not delivered. Open the worker and paste it:\n\n"+
			"  %s\n\nOr give the worker up, with %s. Until then it keeps its place in the run.\n\n%s\n",
			w.Issue, a.hints.Attach(w.ID, w.Worktree), a.hints.Remove(w.ID, w.Worktree), text)
	case err == nil:
		_, _ = fmt.Fprintf(out, "#%d: answer sent to worker %s\n", w.Issue, w.ID)
	}

	return err
}

// load returns the state of the run as the log has it.
func (a *answerer) load() (core.State, error) {
	events, err := store.Load(filepath.Join(a.dir, store.LogFile))
	if err != nil {
		return core.State{}, fmt.Errorf("failed to read the run's event log: %w", err)
	}

	state, err := replay(events)
	if err != nil {
		return core.State{}, fmt.Errorf("failed to replay the run's event log: %w", err)
	}

	return state, nil
}

// question returns the state of the run as the log has it, and takes the agent and its hints from it. It returns an
// error when the run or the worker of issue is not there, when the worker has reached its end, or when the run's agent
// is not known.
func (a *answerer) question(ctx context.Context, issue int) (core.State, error) {
	state, err := a.load()
	if err != nil {
		return core.State{}, err
	}

	if !state.Run.Started {
		return core.State{}, fmt.Errorf("no run yet for %s, milestone %s: use --repo and --milestone to name another run",
			a.key.Repo, orNone(a.key.Milestone))
	}

	a.agent = state.Run.Config.Agent

	if a.hints, err = agentHints(ctx, a.agent, state.Run.Config.Checkout); err != nil {
		return core.State{}, err
	}

	if w := state.Workers[issue]; !w.Active() {
		return core.State{}, core.CheckAnswer(&state, &core.AnswerRequest{Issue: issue}, a.hints)
	}

	return state, nil
}

// give gives r to its worker: in this process when no other one works on the run, or else through that one.
func (a *answerer) give(ctx context.Context, r *core.AnswerRequest) error {
	for {
		err := a.direct(ctx, r)

		if _, ok := errors.AsType[*store.LockedError](err); !ok {
			return err
		}

		if settled, err := a.handOver(ctx, r); settled || err != nil {
			return err
		}
		// The other process is gone and has not taken the answer.
	}
}

// send opens the log, which keeps every other process from it, and gives r to its worker.
func (a *answerer) send(ctx context.Context, r *core.AnswerRequest) (err error) {
	log, err := store.Open(a.dir, systemClock{})
	if err != nil {
		return fmt.Errorf("failed to open the run's event log: %w", err)
	}

	defer func() { err = errors.Join(err, log.Close()) }()

	dir, err := findCheckout(ctx, a.key.Repo)
	if err != nil {
		return err
	}

	gitDir, err := gitCommonDir(ctx, dir)
	if err != nil {
		return err
	}

	// The settings of the run are not known here: a Kiro worker is resumed with the tools trusted that its job records.
	agent, err := newAgent(a.agent, dir, gitDir, workfiles.Skill{}, kiro.Options{TrustFromJob: true})
	if err != nil {
		return err
	}

	// The session is resumed by this process, so it bills what this one's environment says.
	billing := billingCheck{source: agent.runtime, in: a.in, out: a.out, now: systemClock{}.Now(), yes: a.yes}
	if err := billing.run(ctx); err != nil {
		return fmt.Errorf("the answer was not sent: %w", err)
	}

	return engine.New(engine.Config{Store: log, Runtime: agent.runtime, Hints: agent.hints}).Answer(ctx, *r)
}

// handOver hands r to the process that has the log open and waits until the log says what became of it. It returns
// false when that process ended without taking r.
func (a *answerer) handOver(ctx context.Context, r *core.AnswerRequest) (settled bool, err error) {
	if err := a.box.Put(*r); err != nil {
		return false, err
	}

	_, _ = fmt.Fprintln(a.out, "Handed the answer to the running muster, waiting until it is sent...")

	timeout := time.NewTimer(a.patience)
	defer timeout.Stop()

	for {
		// Asked first: what a process that is gone has recorded is in the log by now.
		alive, aliveErr := a.inUse(a.dir)

		done, given, err := a.outcome(r)

		switch {
		case done:
			return true, err
		case err != nil:
			return true, a.takeBack(r, err)
		}

		if !alive && aliveErr == nil {
			mine, err := a.box.Withdraw(r.ID)

			switch {
			case err != nil:
				return true, err
			case mine:
				return false, nil
			case given != "":
				return true, engine.NewNotDeliveredError(given, "muster ended while it was sending the answer, so it may have arrived")
			default:
				return true, errors.New("the running muster ended before it sent the answer: try again")
			}
		}

		select {
		case <-time.After(a.poll):
			continue
		case <-ctx.Done():
			err = errors.New("interrupted")
		case <-timeout.C:
			err = fmt.Errorf("the running muster did not send the answer within %s", a.patience)
		}

		return true, a.takeBack(r, err)
	}
}

// takeBack withdraws r, as the wait for its outcome ended with err, and returns err with what that means for r.
func (a *answerer) takeBack(r *core.AnswerRequest, err error) error {
	if mine, werr := a.box.Withdraw(r.ID); werr != nil || !mine {
		return errors.Join(fmt.Errorf("%w, but the running muster has the answer and may still send it: look at muster status", err), werr)
	}

	return fmt.Errorf("%w, the answer was not sent", err)
}

// cleanedError is an error whose message is safe to print on a terminal. It may hold text of a worker.
type cleanedError struct{ err error }

// cleanError returns err with a message that is safe to print, or nil when err is nil.
func cleanError(err error) error {
	if err == nil {
		return nil
	}

	return &cleanedError{err: err}
}

// Error returns the message without control characters, in its own lines.
func (e *cleanedError) Error() string {
	lines := strings.Split(e.err.Error(), "\n")
	for i := range lines {
		lines[i] = cleanText(lines[i])
	}

	return strings.Join(lines, "\n")
}

// Unwrap returns the error as it was.
func (e *cleanedError) Unwrap() error { return e.err }

// outcome looks in the log for what became of r. done is true when it is settled; err is nil then if the worker got the
// answer. given is the session id of the worker once the answer was recorded.
func (a *answerer) outcome(r *core.AnswerRequest) (done bool, given string, err error) {
	events, err := store.Load(filepath.Join(a.dir, store.LogFile))
	if err != nil {
		return false, "", fmt.Errorf("failed to read the run's event log: %w", err)
	}

	for i := range events {
		var p struct {
			Request string `json:"request"`
			ID      string `json:"id"`
			Reason  string `json:"reason"`
			Issue   int    `json:"issue"`
			NotSent bool   `json:"not_sent"`
		}

		switch events[i].Type {
		case core.EventAnswerGiven, core.EventAnswerDelivered, core.EventAnswerFailed, core.EventAnswerRefused:
			if err := json.Unmarshal(events[i].Payload, &p); err != nil {
				return false, "", fmt.Errorf("failed to read the run's event log: %w", err)
			}
		default:
			continue
		}

		// A question is answered once and one answer is sent at a time, so the next outcome for the issue is that of r.
		switch {
		case p.Request == r.ID && events[i].Type == core.EventAnswerRefused:
			return true, "", core.NewAnswerRefusedError(p.Reason)
		case p.Request == r.ID:
			given = p.ID
		case given != "" && p.Issue == r.Issue && events[i].Type == core.EventAnswerDelivered:
			return true, given, nil
		case given != "" && p.Issue == r.Issue && events[i].Type == core.EventAnswerFailed:
			if p.NotSent {
				return true, given, engine.NewNotSentError(p.Reason)
			}

			return true, given, engine.NewNotDeliveredError(p.ID, p.Reason)
		}
	}

	return false, given, nil
}
