package kiro

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// psTimeout limits a look at the processes with ps.
const psTimeout = 10 * time.Second

// process is a program that runs, as ps lists it.
type process struct {
	// command is the command line, as ps prints it.
	command string
	// pid is the process id.
	pid int
}

// processes are the programs that ran at one moment. The zero value is a list that could not be read: a process then
// counts as kiro-cli when its id exists.
type processes struct {
	list []process
	// listed is true when ps listed the processes.
	listed bool
}

// processes reads the list of the processes with ps, once for all the workers a call looks at.
func (r *Runtime) processes(ctx context.Context) processes {
	ctx, cancel := context.WithTimeout(ctx, psTimeout)
	defer cancel()

	out, err := r.runner.Run(ctx, "", "ps", []string{"-axww", "-o", "pid=,command="})
	if err != nil {
		return processes{}
	}

	return parseProcesses(string(out.Stdout))
}

// parseProcesses returns the processes of the output of ps -o pid=,command=. A line that does not start with a process
// id continues the command of the line before it, for a ps that prints the new lines of an argument as they are.
func parseProcesses(out string) processes {
	ps := processes{listed: true}

	for line := range strings.Lines(out) {
		line = strings.TrimRight(line, "\r\n")

		field, command, _ := strings.Cut(strings.TrimLeft(line, " "), " ")

		pid, err := strconv.Atoi(field)
		if err != nil || pid <= 0 {
			if n := len(ps.list); n > 0 {
				ps.list[n-1].command += "\n" + line
			}

			continue
		}

		ps.list = append(ps.list, process{pid: pid, command: command})
	}

	return ps
}

// kiro returns the process id of the kiro-cli of the job j in the job directory dir, and false when none runs. A
// process counts when its command is kiro-cli's and names the job directory, as the prompt of the worker does, or
// resumes the session of the job, as the attach hint does. The recorded process id alone is not enough: another
// kiro-cli, of another worker or the user, may have got the id of one that is gone. It is used alone only when the
// processes could not be listed.
func (p processes) kiro(dir string, j *job) (int, bool) {
	if !p.listed {
		return j.PID, processExists(j.PID)
	}

	inDir := dir + string(filepath.Separator)

	for _, proc := range p.list {
		if !strings.Contains(proc.command, kiroCLI) {
			continue
		}

		switch {
		case strings.Contains(proc.command, inDir),
			j.SessionID != "" && resumes(proc.command, j.SessionID):
			return proc.pid, true
		}
	}

	return 0, false
}

// resumes reports whether command resumes the session id.
func resumes(command, id string) bool {
	return strings.Contains(command+" ", "--resume-id "+id+" ") || strings.Contains(command+" ", "--resume-id="+id+" ")
}

// kiroRuns reports whether the kiro-cli of the job j in the job directory dir runs, see processes.kiro, and returns its
// process id.
func (r *Runtime) kiroRuns(ctx context.Context, dir string, j *job) (int, bool) {
	return r.processes(ctx).kiro(dir, j)
}

// running reports whether the kiro-cli of the job j in the job directory dir runs, see processes.kiro.
func (r *Runtime) running(ctx context.Context, dir string, j *job) bool {
	_, ok := r.kiroRuns(ctx, dir, j)

	return ok
}
