package kiro

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"strings"
)

// Errors for a kiro-cli that cannot run the workers on the engine they need, see engineFlag.
var (
	// ErrNoEngine means kiro-cli does not know the option that names the engine, or the engine.
	ErrNoEngine = errors.New("this kiro-cli does not know " + engineFlag + ", which muster needs: update Kiro CLI with kiro-cli update")
	// ErrEngineFailed means kiro-cli knows the engine and could not start it.
	ErrEngineFailed = errors.New("kiro-cli cannot run its " + engineV3 + " engine, which muster needs: see what " +
		"kiro-cli chat " + engineFlag + " says in a terminal, and update or reinstall Kiro CLI")
)

// refusesEngine reports whether line is what kiro-cli says when it does not know engineFlag, such as: error: unexpected
// argument '--agent-engine' found.
func refusesEngine(line string) bool {
	return strings.HasPrefix(line, "error: ") && strings.Contains(line, "'--agent-engine")
}

// engineError returns an error wrapping ErrNoEngine or ErrEngineFailed when the engine is why a kiro-cli exited before it
// had a session, and nil when it is not. runError is the message of the runError event of its stream, "" for none. stderr
// is the path of its standard error, of which the first offset bytes are from earlier runs.
func engineError(runError, stderr string, offset int64) error {
	lines := []string{runError}

	// What cannot be read only leaves the reason out, as in lastLine.
	if data, err := os.ReadFile(stderr); err == nil && int64(len(data)) > offset {
		lines = append(lines, strings.Split(string(data[offset:]), "\n")...)
	}

	for _, line := range lines {
		switch {
		case refusesEngine(line):
			return fmt.Errorf("%w (%s)", ErrNoEngine, clean(line))
		// The engine was not found or not started, or it ended before it answered.
		case strings.Contains(line, "the "+engineV3+" engine"), strings.Contains(line, "ACP initialize failed"):
			return fmt.Errorf("%w (%s)", ErrEngineFailed, clean(cmp.Or(runError, line)))
		}
	}

	return nil
}
