package claude

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// Errors wrapped by the errors KeepNotes returns.
var (
	// ErrCopyDiffers means a copy of the notes does not have all that is in the notes.
	ErrCopyDiffers = workfiles.ErrCopyDiffers
	// ErrLinkOutside means the notes have a symbolic link to something that is not in them and may go with the worker.
	ErrLinkOutside = workfiles.ErrLinkOutside
	// ErrStillWorking means the session goes on after its result, so its notes may not be complete.
	ErrStillWorking = errors.New("the worker is still working")
	// ErrAsksQuestion means the session ended its turn with a question to the user.
	ErrAsksQuestion = errors.New("the worker asks a question")
	// ErrOtherCheckout means the worker belongs to another checkout of the repository than the one muster runs in.
	ErrOtherCheckout = errors.New("the worker belongs to another checkout, run muster there")
)

// turnTimeout is how long KeepNotes waits for a session to end its turn. The result is the last thing a worker writes,
// so little is left to do then.
const turnTimeout = 2 * time.Minute

// missingGrace is how long a session that has a job directory must be missing from the list to be over. The list can
// lack sessions while Claude's daemon restarts.
const missingGrace = 30 * time.Second

// SplitNotesError is returned for a worker that left notes in both places of its job directory. Keeping one of them
// would lose the other, and which one counts is for the user to say.
type SplitNotesError struct {
	// First and Second are the two directories.
	First, Second string
}

// newSplitNotesError returns a *SplitNotesError for the directories first and second.
func newSplitNotesError(first, second string) *SplitNotesError {
	return &SplitNotesError{First: first, Second: second}
}

// Error returns the message, naming both directories.
func (e *SplitNotesError) Error() string {
	return "notes split between " + e.First + " and " + e.Second
}

// KeepNotes copies the notes of a worker from its job directory, which claude rm deletes, to the git directory of the
// checkout. The copy is made next to its final place, compared with the notes and only then put there, so a failure
// leaves nothing half done. Notes of an earlier worker that are in the way are renamed to
// <issue>.prev-<timestamp>.
//
// It first waits until the session has ended its turn. It returns a *SplitNotesError when the worker left notes in two
// places, and errors wrapping ErrStillWorking, ErrAsksQuestion, ErrOtherCheckout, ErrLinkOutside or ErrCopyDiffers.
func (r *Runtime) KeepNotes(ctx context.Context, cmd core.KeepNotes) (core.NotesKept, error) {
	if err := r.awaitTurnEnd(ctx, cmd.ID); err != nil {
		return core.NotesKept{}, err
	}

	places, err := r.jobNotes(cmd.Issue, cmd.ID)
	if err != nil {
		return core.NotesKept{}, err
	}

	if len(places) > 1 {
		return core.NotesKept{}, newSplitNotesError(places[0], places[1])
	}

	job, err := r.notesJob(cmd.Issue, cmd.ID)
	if err != nil {
		return core.NotesKept{}, err
	}

	return workfiles.Keep(r.gitDir, cmd, job, r.now())
}

// awaitTurnEnd waits until session id has ended its turn. A session is over when its job directory is gone, or when it
// is not listed, or listed without a state, for missingGrace. Until the time is up a list that cannot be read is read again.
func (r *Runtime) awaitTurnEnd(ctx context.Context, id string) error {
	var missingSince time.Time

	for until := r.now().Add(turnTimeout); ; {
		agents, err := r.agents(ctx)
		i := slices.IndexFunc(agents, func(a agent) bool { return a.ID == id && a.State != "" })

		switch {
		case err != nil:
		case i < 0 && isGone(r.jobDir(id)):
			return nil
		case i < 0 && missingSince.IsZero():
			missingSince = r.now()
		case i < 0:
			if r.now().Sub(missingSince) >= missingGrace {
				return nil
			}
		default:
			missingSince = time.Time{}

			if cwd := agents[i].Cwd; cwd != "" && !isWithin(r.dir, cwd) {
				return fmt.Errorf("%w: %s", ErrOtherCheckout, cwd)
			}

			if agents[i].turnEnded() {
				return r.checkNoQuestion(agents[i].SessionID)
			}
		}

		if !r.now().Before(until) {
			return cmp.Or(err, ErrStillWorking) //nolint:wrapcheck // picks one of two errors of this package
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(r.sessionPoll):
		}
	}
}

// checkNoQuestion returns an error wrapping ErrAsksQuestion when the last message of the session asks the user something.
func (r *Runtime) checkNoQuestion(sessionID string) error {
	last, err := r.lastMessage(sessionID)
	if err != nil {
		return err
	}

	if last.isQuestion() {
		return ErrAsksQuestion
	}

	return nil
}

// isWithin reports whether path is the directory dir or in it.
func isWithin(dir, path string) bool {
	rel, err := filepath.Rel(resolvePath(dir), resolvePath(path))

	return err == nil && filepath.IsLocal(rel)
}
