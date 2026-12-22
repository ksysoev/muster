package kiro

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// psTimeout limits a look at the processes with ps and lsof.
const psTimeout = 10 * time.Second

// process is a program that runs, as ps lists it.
type process struct {
	// command is the command line, as ps prints it.
	command string
	// cwd is the working directory, as lsof prints it, empty when it is not known. It is read for kiro-cli only.
	cwd string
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

// processes reads the list of the processes with ps, once for all the workers a call looks at, and the working
// directories of the kiro-cli among them with lsof.
func (r *Runtime) processes(ctx context.Context) processes {
	ctx, cancel := context.WithTimeout(ctx, psTimeout)
	defer cancel()

	out, err := r.runner.Run(ctx, "", "ps", []string{"-axww", "-o", "pid=,command="})
	if err != nil {
		return processes{}
	}

	ps := parseProcesses(string(out.Stdout))
	r.readCwds(ctx, &ps)

	return ps
}

// readCwds sets the working directory of the kiro-cli processes of ps, as lsof prints it. It is a best effort: when
// lsof is missing or fails, the directories stay unknown. lsof also fails when one of the processes has exited
// meanwhile, and then still prints the others.
func (r *Runtime) readCwds(ctx context.Context, ps *processes) {
	var pids []string

	for _, proc := range ps.list {
		if strings.Contains(proc.command, kiroCLI) {
			pids = append(pids, strconv.Itoa(proc.pid))
		}
	}

	if len(pids) == 0 {
		return
	}

	out, _ := r.runner.Run(ctx, "", "lsof", []string{"-w", "-a", "-d", "cwd", "-p", strings.Join(pids, ","), "-Fpn"})

	cwds := parseCwds(string(out.Stdout))
	for i := range ps.list {
		ps.list[i].cwd = cwds[ps.list[i].pid]
		if ps.list[i].cwd == "" && strings.Contains(ps.list[i].command, kiroCLI) {
			ps.list[i].cwd = procCwd(ps.list[i].pid)
		}
	}
}

// procCwd returns the working directory of the process pid from /proc, for a Linux without lsof, or "" when it cannot
// be read.
func procCwd(pid int) string {
	cwd, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
	if err != nil {
		return ""
	}

	return cwd
}

// parseCwds returns the working directory of each process id in the output of lsof -d cwd -Fpn: a line "p<pid>"
// starts a process and a line "n<path>" names its file.
func parseCwds(out string) map[int]string {
	cwds := make(map[int]string)
	pid := 0

	for line := range strings.Lines(out) {
		line = strings.TrimRight(line, "\r\n")

		switch {
		case strings.HasPrefix(line, "p"):
			pid, _ = strconv.Atoi(line[1:])
		case strings.HasPrefix(line, "n") && pid > 0:
			cwds[pid] = line[1:]
		}
	}

	return cwds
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
// process counts when its command is kiro-cli's and names the job directory, as the prompt of the worker does,
// resumes the session of the job, as the attach hint does, or when it runs in the worktree of the job, as a session the
// user opened there with --resume or --resume-picker does. The recorded process id alone is not enough: another
// kiro-cli, of another worker or the user, may have got the id of one that is gone. It is used alone only when the
// processes could not be listed.
func (p processes) kiro(dir string, j *job) (int, bool) {
	if !p.listed {
		return j.PID, processExists(j.PID)
	}

	inDir := dir + string(filepath.Separator)
	worktrees := worktreePaths(j.WorktreePath)

	for _, proc := range p.list {
		if !strings.Contains(proc.command, kiroCLI) {
			continue
		}

		switch {
		case strings.Contains(proc.command, inDir),
			j.SessionID != "" && resumes(proc.command, j.SessionID),
			within(proc.cwd, worktrees):
			return proc.pid, true
		}
	}

	return 0, false
}

// worktreePaths returns the path of a worktree as it is and with its symbolic links resolved, as lsof prints a working
// directory, or nothing when path is empty.
func worktreePaths(path string) []string {
	if path == "" {
		return nil
	}

	paths := []string{filepath.Clean(path)}
	if resolved, err := filepath.EvalSymlinks(path); err == nil && resolved != paths[0] {
		paths = append(paths, resolved)
	}

	return paths
}

// within reports whether the directory dir is one of roots or inside one of them.
func within(dir string, roots []string) bool {
	if dir == "" {
		return false
	}

	for _, root := range roots {
		if dir == root || strings.HasPrefix(dir, root+string(filepath.Separator)) {
			return true
		}
	}

	return false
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

// errNotListed is wrapped by the error of kiroRunsSure when the processes could not be listed.
var errNotListed = errors.New("cannot list the processes to tell whether a kiro-cli runs for the worker")

// kiroRunsSure is kiroRuns for a caller that must not guess: before a message is sent, a kiro-cli that runs for the
// worker may be a session the user resumed, which the recorded process id never names. It returns an error wrapping
// errNotListed when the processes could not be listed, or ctx.Err() when ctx was canceled meanwhile.
func (r *Runtime) kiroRunsSure(ctx context.Context, dir string, j *job) (pid int, running bool, err error) {
	procs := r.processes(ctx)
	if !procs.listed {
		if err := ctx.Err(); err != nil {
			return 0, false, err
		}

		return 0, false, fmt.Errorf("%w: session %s", errNotListed, j.SessionID)
	}

	pid, running = procs.kiro(dir, j)

	return pid, running, nil
}

// running reports whether the kiro-cli of the job j in the job directory dir runs, see processes.kiro.
func (r *Runtime) running(ctx context.Context, dir string, j *job) bool {
	_, ok := r.kiroRuns(ctx, dir, j)

	return ok
}
