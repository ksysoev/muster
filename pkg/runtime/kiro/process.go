package kiro

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// psTimeout limits a look at the processes with ps, and another at their working directories with lsof.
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
	psCtx, cancel := context.WithTimeout(ctx, psTimeout)
	defer cancel()

	out, err := r.runner.Run(psCtx, "", "ps", []string{"-axww", "-o", "pid=,command="})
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
		if isKiro(proc.command) {
			pids = append(pids, strconv.Itoa(proc.pid))
		}
	}

	if len(pids) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, psTimeout)
	defer cancel()

	out, _ := r.runner.Run(ctx, "", "lsof", []string{"-w", "-a", "-d", "cwd", "-p", strings.Join(pids, ","), "-Fpn"})

	cwds := parseCwds(string(out.Stdout))
	for i := range ps.list {
		ps.list[i].cwd = cwds[ps.list[i].pid]
		if ps.list[i].cwd == "" && isKiro(ps.list[i].command) {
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

// isInterpreter reports whether program runs a script named by its first argument, as kiro-cli may be.
func isInterpreter(program string) bool {
	switch program {
	case "sh", "bash", "zsh", "dash", "env", "node":
		return true
	default:
		return false
	}
}

// isKiro reports whether the program of command is kiro-cli: its first word, or its second after an interpreter such
// as sh, is a path whose last element is kiro-cli.
func isKiro(command string) bool {
	words := strings.Fields(command)

	switch {
	case len(words) == 0:
		return false
	case filepath.Base(words[0]) == kiroCLI:
		return true
	default:
		return len(words) > 1 && isInterpreter(filepath.Base(words[0])) && filepath.Base(words[1]) == kiroCLI
	}
}

// argsUnread reports whether command is what ps prints on the system goos for a process that runs but whose arguments it
// could not read, as while the process is in an exec: only its name, in brackets on Linux and in parentheses on macOS. On
// Linux a name in parentheses is an argument that was read, as (sd-pam) of systemd. A process that has exited and was not
// waited for shows as <defunct> and is not one.
func argsUnread(command, goos string) bool {
	if strings.HasPrefix(command, "[") && strings.HasSuffix(command, "]") {
		return true
	}

	return goos != "linux" && strings.HasPrefix(command, "(") && strings.HasSuffix(command, ")")
}

// unread reports whether the process pid runs, is the user's and was listed without its arguments, see argsUnread.
func (p processes) unread(pid int) bool {
	for _, proc := range p.list {
		if proc.pid == pid {
			return argsUnread(proc.command, runtime.GOOS) && ownProcess(pid)
		}
	}

	return false
}

// kiro returns the process id of the kiro-cli of the job j in the job directory dir, and false when none runs. A
// process counts when its command is kiro-cli's and names the job directory, as the prompt of the worker does, or
// resumes the session of the job, as the attach hint does. It also counts when its program is kiro-cli (see isKiro) and
// it runs in worktree, the worktree of the job, or a directory inside it, as a session the user opened there with
// --resume or --resume-picker does; worktree is empty to leave that out. The recorded process id alone is not enough: another
// kiro-cli, of another worker or the user, may have got the id of one that is gone. It is used alone only when the
// processes could not be listed: that is a guess, and a job without a recorded process id then counts as not running.
func (p processes) kiro(dir, worktree string, j *job) (int, bool) {
	if !p.listed {
		return j.PID, processExists(j.PID)
	}

	inDir := dir + string(filepath.Separator)
	worktrees := worktreePaths(worktree)

	for _, proc := range p.list {
		if !strings.Contains(proc.command, kiroCLI) {
			continue
		}

		switch {
		case strings.Contains(proc.command, inDir),
			j.SessionID != "" && resumes(proc.command, j.SessionID),
			isKiro(proc.command) && within(proc.cwd, worktrees):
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

// unknownCwd returns the process id of a kiro-cli of the user whose working directory could not be read and that still
// exists, and false when there is none. One of another user cannot run in the worktree of the user's worker as the
// user, and lsof does not read its directory.
func (p processes) unknownCwd() (int, bool) {
	for _, proc := range p.list {
		if proc.cwd == "" && isKiro(proc.command) && ownProcess(proc.pid) {
			return proc.pid, true
		}
	}

	return 0, false
}

// jobWorktree returns the worktree of the worker of the job directory dir, which is named after it, or "" when dir is
// not a job directory of the runtime. It does not trust the worktree path of job.json, which the worker can write.
func (r *Runtime) jobWorktree(dir string) string {
	name := filepath.Base(dir)
	if !validName(name) || filepath.Dir(dir) != r.jobsRoot() {
		return ""
	}

	return r.worktreePath(name)
}

// startedRuns reports whether the kiro-cli that muster started for the job j in the job directory dir runs, see
// processes.kiro, and returns its process id. That kiro-cli has not given a session id yet: one in the worktree, which
// the user may run there, does not count. When the processes cannot be listed, the process id that muster recorded at
// the start counts if it exists. It counts too while ps cannot read the arguments of that process, as for a moment while
// a kiro-cli that has just started is in an exec. Only the waits after a start may trust it like that: later the id may
// be that of another process, whose arguments can never be read.
func (r *Runtime) startedRuns(ctx context.Context, dir string, j *job) (int, bool) {
	procs := r.processes(ctx)

	if pid, ok := procs.kiro(dir, "", j); ok {
		return pid, true
	}

	return j.PID, procs.unread(j.PID)
}

// errNotListed is wrapped by the error of kiroRunsSure when the processes could not be listed.
var errNotListed = errors.New("cannot list the processes to tell whether a kiro-cli runs for the worker")

// kiroRunsSure reports whether the kiro-cli of the worker with the session id, whose job in the job directory dir is j,
// runs, see processes.kiro, and returns its process id. A kiro-cli in the worker's worktree counts, and so does one
// that resumes the session id, which the log of the run has, when j has no session or names another one. It is for a
// caller that must not guess, before a message is sent, the notes are kept or the worker is removed: a kiro-cli that
// runs for the worker may be a session the user resumed, which the recorded process id never names, or one whose
// process id was not recorded, which the list of the processes alone shows. It returns an error wrapping errNotListed
// when the processes could not be listed or, when none runs for the worker, the working directory of a kiro-cli could
// not be read, or ctx.Err() when ctx was canceled meanwhile.
func (r *Runtime) kiroRunsSure(ctx context.Context, dir, id string, j *job) (pid int, running bool, err error) {
	procs := r.processes(ctx)
	if !procs.listed {
		if err := ctx.Err(); err != nil {
			return 0, false, err
		}

		return 0, false, fmt.Errorf("%w: session %s", errNotListed, id)
	}

	worktree := r.jobWorktree(dir)

	pid, running = procs.kiro(dir, worktree, j)
	if !running && j.SessionID != id {
		pid, running = procs.kiro(dir, worktree, &job{SessionID: id})
	}

	if running || worktree == "" {
		return pid, running, nil
	}

	if other, ok := procs.unknownCwd(); ok {
		return 0, false, fmt.Errorf("%w: session %s: the working directory of kiro-cli (pid %d) is not known",
			errNotListed, id, other)
	}

	return 0, false, nil
}

// startedRunning reports whether the kiro-cli that muster started with the process id pid for the job directory dir
// runs, see startedRuns.
func (r *Runtime) startedRunning(ctx context.Context, dir string, pid int) bool {
	_, ok := r.startedRuns(ctx, dir, &job{PID: pid})

	return ok
}
