package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ErrAgentList is wrapped by the error for a session list that cannot be read.
var ErrAgentList = errors.New("unexpected output of claude agents --json (try updating Claude Code)")

// listTimeout limits the calls that only read.
const listTimeout = 30 * time.Second

// agent is one row of claude agents --json.
type agent struct {
	// ID is the short id, the one claude attach takes. Interactive sessions have none.
	ID string `json:"id"`
	// SessionID is the full id, which names the transcript.
	SessionID string `json:"sessionId"`
	Name      string `json:"name"`
	// Cwd is the worktree while a process holds the session, and the main checkout once it is stopped.
	Cwd  string `json:"cwd"`
	Kind string `json:"kind"`
	// WaitingFor names the prompt a blocked session shows. It is empty for a question in plain text.
	WaitingFor string `json:"waitingFor"`
	State      string `json:"state"`
	// PID is the process that holds the session, 0 when there is none.
	PID int `json:"pid"`
	// StartedAt is in milliseconds since the epoch.
	StartedAt int64 `json:"startedAt"`
}

// turnEnded reports whether the session does nothing and waits for no prompt, so that it writes nothing more by itself. A row without a state is a session that is over.
func (a *agent) turnEnded() bool {
	switch a.State {
	case "", stateDone, stateStopped, stateFailed:
		return true
	case stateBlocked:
		return a.WaitingFor == ""
	default:
		return false
	}
}

// agents returns every session claude knows, stopped ones included. Anything but a JSON array is an error, so a
// broken claude never looks like one without sessions.
func (r *Runtime) agents(ctx context.Context) ([]agent, error) {
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()

	out, err := r.runner.Run(ctx, r.dir, "agents", "--json", "--all")
	if err != nil {
		return nil, fmt.Errorf("failed to list Claude Code sessions: %w", err)
	}

	if !bytes.HasPrefix(bytes.TrimSpace(out.Stdout), []byte("[")) {
		return nil, fmt.Errorf("%w: not a JSON array", ErrAgentList)
	}

	var agents []agent
	if err := json.Unmarshal(out.Stdout, &agents); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAgentList, err)
	}

	return agents, nil
}
