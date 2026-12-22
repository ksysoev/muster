# Kiro CLI runtime: what a non-interactive chat lets muster see and do

Result of the spike in issue #78. All observations are from Kiro CLI **3.10.2** on macOS (arm64), in a throwaway repository, recorded on 2026-12-22. Nothing here is documented behavior of Kiro CLI; it is what the installed CLI did. A later version can change it. The runtime is `pkg/runtime/kiro`; it is chosen with `muster run --agent kiro`.

## 1. Checks before a run

| Check | What muster runs | Fails when |
|---|---|---|
| Installed | `kiro-cli --version` | `kiro-cli` is not in `PATH`: install it from https://kiro.dev/docs/cli/ |
| Logged in | `kiro-cli whoami` | It exits non-zero or says `Not logged in` (logged in: exit 0, `Logged in with Builder ID` and the email; logged out: exit 1, `Not logged in`): run `kiro-cli login` |
| Default branch | `git symbolic-ref --short refs/remotes/origin/HEAD` | origin has no default branch in the checkout: run `git remote set-head origin --auto` (no worker could start) |
| Skill | `git symbolic-ref`, `git cat-file -e` | No `implement-issue/SKILL.md` in `~/.kiro/skills` or `~/.agents/skills`, nor in `.kiro/skills` or `.agents/skills` of the default branch of origin as last fetched; one that is only in the checkout is named, with the advice to commit and push it |

Kiro offered user skills from `~/.agents/skills/<name>/SKILL.md` (seen) and `~/.kiro/skills/<name>/SKILL.md`, and workspace skills from `<checkout>/.kiro/skills/<name>/SKILL.md` (seen) and `.agents/skills` (assumed). A workspace skill counts only when it is on the default branch of origin, since the worktrees of the workers are made from it. No billing question is asked: the workers use the credits of the Kiro plan.

## 2. Starting a worker

Kiro CLI has no background sessions, so muster makes what Claude Code makes itself:

1. The worktree `.muster/worktrees/issue-<n>` of the main checkout, detached at the default branch of origin: `git symbolic-ref --short refs/remotes/origin/HEAD`, `git fetch origin <branch>`, `git worktree add --detach <path> origin/<branch>`. The skill makes its own branch. `.muster/` is added to `<git dir>/info/exclude` once. Each git command has its own 2-minute limit; when `git worktree add` fails or runs out of time, what it left is removed (the directory, then `git worktree prune`). A worktree that is there already is reported (`WorktreeExistsError`) and never touched. So is a job directory that is left without its worktree: it is reported as a `WorktreeExistsError` naming the job directory, with the advice to remove it, so that only that issue is skipped and the run goes on.
2. The job directory `<git common dir>/muster/kiro/issue-<n>`, with `job.json` (issue, worktree, request and start times, pid, session id, and the trust flag the worker was started with, see §5), written through a temporary file and a rename.
3. `kiro-cli chat --no-interactive --output-format stream-json --trust-all-tools <prompt>` in the worktree, or `--trust-tools=<list>` from the `kiro_trust_tools` setting. The setting set to nothing (an empty `MUSTER_KIRO_TRUST_TOOLS`, a null or empty key of the config file, an empty `--kiro-trust-tools`) trusts no tools (`--trust-tools=`), never all of them. The setting set to `all` and nothing else (spaces around it do not count, the case does) trusts all tools (`--trust-all-tools`), as when it is not set; `all` in a list is a tool's name like the others, and a value with a comma or a second item, a blank one too, is a list: `all,` trusts only the tool named `all`. The run's log records the setting in the run's configuration (`kiro_trust_tools`: no key for all tools, `[]` for none, or the list), and a `muster run` that resumes the run and is given no setting uses the recorded one, so its next workers get the same flag. A setting given on resume replaces the recorded one, and muster prints `kiro_trust_tools changes from <old> to <new>.` once its startup checks have passed. Giving `all` on resume is the way to go back to all tools: the recorded key is dropped again. A log from before the setting was recorded trusts all tools. Its standard input is `/dev/null`, its standard output goes to `stream.jsonl` and its standard error to `stderr.log` in the job directory, and it runs in a session of its own (`setsid`), so the Ctrl-C of muster's terminal does not reach it and it goes on when muster ends. `MUSTER_JOB_DIR` is set to the job directory.
4. The prompt is `/implement-issue <issue url> [rounds]`, then what a worker is told under muster: to end its turn with a final message whose line starts with `QUESTION:` when it needs the user, and to keep its notes in `<job dir>/implement-issue/<n>`, an absolute path (Kiro sets no `CLAUDE_JOB_DIR`).
5. muster waits up to a minute for the first event with a `data.sessionId` (`sess_<uuid>`). That id is the worker's id.

A kiro-cli that exits without a session id is a failed start: muster says the last line of its standard error, and removes the worktree and the job directory it made. One that still runs without an id after the wait, or a start that Ctrl-C cut short, may or may not have a session (`core.ErrStartUnknown`); the next look (`FindWorker`) reads the job directory and its stream again.

## 3. The stream

stdout is JSON Lines. The first event is `{"type":"runStarted","data":{...}}`; then `sandboxStatus`, `sessionUpdate` and `metadata` events, all with `data.sessionId`. The last one, when the turn ends:

```json
{"type":"runFinished","data":{"sessionId":"sess_...","status":"success","stopReason":"end_turn","finalText":"...","finalTextTruncated":false}}
```

Tool calls are `sessionUpdate` events with `update.sessionUpdate` set to `tool_call` or `tool_call_update` (`status` `in_progress` or `completed`), text is `agent_message_chunk`, and the turn is `session_info_update` with `_meta.kiro.kind` set to `turn_start`, `turn_end` or `focus_update`. muster reads only the session id and `runFinished`; other events and a last line that is still being written are skipped.

`--no-interactive` runs exactly one turn and exits 0. A tool that is not trusted is denied without asking (standard error: `[denied] tool permission approval is not supported in non-interactive mode...`), and the turn goes on and ends normally: there is no state that waits for a permission. `kill -9` of the kiro-cli pid takes its children with it, and the stream ends without `runFinished`.

## 4. States

muster lists the processes once per look (`ps -axww -o pid=,command=`) and counts a worker's kiro-cli as running when the command contains `kiro-cli` and names the job directory (the prompt has `<job dir>/implement-issue/<n>`, so a worker whose pid was not recorded is still found), has `--resume-id <session id>` (the session the user opened with the attach hint), or is kiro-cli itself (the program, or the script after `sh`, `bash`, `zsh`, `dash`, `env` or `node`, is named `kiro-cli`) running in the worker's worktree or a directory inside it (a session the user opened there with `kiro-cli chat --resume` or `--resume-picker`, which names neither; any kiro-cli the user runs there counts). The worktree is the one named after the job directory, not the `worktreePath` of `job.json`, which the worker can write. The working directories of the kiro-cli processes are read once per look with `lsof -w -a -d cwd -p <pids> -Fpn`, or from `/proc/<pid>/cwd` when lsof does not give one; when neither can be read, only the command counts, except before a message is sent: then a kiro-cli of the user whose directory is not known and that still runs makes the message not sent, as when `ps` fails (lsof has a timeout of its own, 10 s). While muster waits for the session id of a kiro-cli it started, or for a resumed run to take its message, only the command counts. The pid of `job.json` alone is not enough: another program, or another kiro-cli, may have got it. When `ps` cannot be run, the pid of `job.json` counts if it exists. The same check is made everywhere: by the states below, `FindWorker`, the wait for the session id, `KeepNotes` and `RemoveWorker`. Then muster looks at the end of the stream. A `result.md` in the notes comes first, as for Claude Code workers, and is parsed the same way (`pkg/runtime/workfiles`).

| Worker | pid | Stream | Reported as | Fixture |
|---|---|---|---|---|
| Working | kiro-cli runs (also a resumed session) | anything | working, with the step from `log.md` and the time of the stream or notes | `stream/working.jsonl` |
| Ended its turn | gone | `runFinished`, `status` `success`, no `QUESTION:` line | ended (`stopped`) | `stream/done.jsonl` |
| Asks a question | gone | `runFinished` whose `finalText` has a line starting with `QUESTION:` | blocked on the question | `stream/question.jsonl` |
| A tool was denied | gone | `runFinished`, `success` | ended (`stopped`) | `stream/permission-denied.jsonl` |
| Killed or crashed | gone | no `runFinished` | ended (`failed`) | `stream/died.jsonl` (the same stream as `working`) |
| Failed turn | gone | `runFinished` with another `status` | ended (`failed`) | none recorded |
| Gone | none | no job directory | ended (`gone`) | none |

The fixtures are in `pkg/runtime/kiro/testdata`, redacted: paths are `/home/user` and `/work/repo`, session ids `sess_aaaa000N-...`, and the bulky command and configuration list events are dropped. The tests run a fake `kiro-cli` that writes them.

## 5. Answers and fixes

A worker whose turn ended is sent a message, the user's answer or the fix of a pull request, by resuming its session for one more turn:

```sh
kiro-cli chat --resume-id <session id> --no-interactive --output-format stream-json <trust flag> "<message>"
```

It runs detached in the worker's worktree, like the first turn, with `MUSTER_JOB_DIR` set, and its standard output and error are appended to `stream.jsonl` and `stderr.log` of the job directory. So the worker counts as working while it runs (its command has `--resume-id <session id>`), and its new `runFinished` is the end of the stream that the states of §4 read. The pid in `job.json` becomes that of the resumed run. Seen with 3.10.2: the same session id is in every event, the conversation is kept, and the run ends with `runFinished` (`stream/resumed.jsonl`).

- **Trust.** In `muster run` the resumed run trusts the tools of the run's settings, as a new worker does: those given to this `muster run`, else those the run's log records. `muster answer` does not know those settings: it uses the trust flag the worker was started with, recorded in `job.json` (`trustFlag`). The job directory is in reach of the worker, so that flag must be `--trust-all-tools` or `--trust-tools=<list>` and nothing else, and a job without it (of an older muster) is not resumed by `muster answer`: the error names the command that opens the session. The worktree that `job.json` names must be the one muster made, `.muster/worktrees/<name>`, or nothing is started. A worker that may write files can still change the recorded flag to `--trust-all-tools`, as it can change any file of the user (a Kiro agent configuration in its worktree among them): trusting it with file writes is trusting it with the rest.
- **Visible.** The message is one argument of `kiro-cli`, like the first prompt, so `ps` shows it to the users of the machine while the turn runs. Do not answer with secrets on a shared machine.
- **Taken.** The message is taken when an event `sessionUpdate` of the session has `update._meta.kiro.kind` set to `user_message_id_assigned` (it comes early, before `turn_start`), or a `runFinished` of the session with `status` `success` appears. muster waits up to a minute for it and returns success then.
- **Not sent** (`core.ErrNotSent`, the message can be given again): nothing is started when the message is longer than 120000 bytes with the answer's intro (one argument; Linux takes at most 131072), when no job has the session, when its worktree is gone, when a kiro-cli runs for the worker (its own or a session the user resumed: that is also the only way a Kiro worker waits for a permission, so it is never answered), when the processes cannot be listed (`ps` fails: the pid of `job.json` never names a session the user resumed, so muster does not guess) or the working directory of a running kiro-cli cannot be read (see §4), when kiro-cli cannot be started, or, for an answer, when the stream does not end with the question, the user answered it in a session of their own (a `result.md` newer than the stream) or the stream changed since the question was reported. A resumed run that exits before any event names a session, or with a `runError` or a `runFinished` that is not a `success` before the message was taken (also after the session loaded), took nothing either: an unknown session gives `runStarted`, then `{"type":"runError","data":{"sessionId":null,"stage":"init","message":"Session '...' not found"}}`, `error: ACP load_session failed` on standard error and exit 1 (`stream/resume-failed.jsonl`). muster then cuts the stream back to its old size and sets its time back, so the worker asks the same question as before, and says the `runError` message or the last line of standard error.
- **Maybe sent** (an error without `core.ErrNotSent`): the run exited after it loaded the session without a `runError` or a failed `runFinished` and without saying it took the message, it did not say so within the minute, or muster was stopped while it waited. The stream is left as it is.

`PrepareFix` waits up to 2 minutes until no kiro-cli runs for the worker, as far as `ps` shows (else it fails with `ErrBusy`, writing nothing; muster stopped meanwhile writes nothing either), then writes the details to `<job dir>/implement-issue/<n>/<file>` and renames `result.md` to the name it is given (something there already is renamed to `<name>.prev-<timestamp>`); it is safe to repeat. A worker without a job directory, or whose worktree is gone, can never be resumed: the error also wraps `core.ErrWorkerGone`, so muster gives the pull request to the user. `SendFix` then resumes the session with the fix message, as above.

`kiro-cli chat --resume-id sess_<uuid>` resumes a session from any directory, but its tools run in the current one, so the hint to open a worker yourself is `cd .muster/worktrees/issue-<n> && kiro-cli chat --resume-id <id>`.

## 6. Notes and removal

Once kiro-cli has exited, also a session the user resumed (muster waits up to 2 minutes, then reports the worker as still working), and unless its last message is a question that was not answered (a `result.md` newer than the stream means the user answered it in the resumed session and the worker finished there), the notes in `<job dir>/implement-issue/<n>` are copied to `<git common dir>/implement-issue/<n>` exactly as for Claude Code workers: through a copy that is checked before it is put in place, with earlier notes renamed to `<n>.prev-<timestamp>` and never deleted. Then muster removes the worker:

1. A worker whose kiro-cli still runs, also a session the user resumed, is not removed.
2. `git status --porcelain` in the worktree must be empty, and `git log HEAD --not --remotes` must show no commit: otherwise the removal stops, and muster reports the uncommitted changes or the number of commits that are not pushed and their branch. It never forces anything. The commits that the worker's merged pull request holds do not stop the removal, also when the branch is gone from the remote and pruned (a squash or rebase merge leaves them on no remote branch): when muster knows the head commit the pull request was merged at and the repository has it, the check is `git log HEAD --not --remotes <merged head>`. Commits made after that head still stop it. muster learns the head when it merges the pull request or sees it merged at a look at the merge gate; when it does not know it, as in a run with `--no-merge` or after a cleanup that was cut short, it reads the head from GitHub before the removal. When that read fails, the removal stops, the message names the commands that remove the worker by hand (they run from any directory, with the paths quoted for the shell), and the next `muster run` that resumes the run reads the head again.
3. `git worktree remove <path>`, then `git branch -D <branch>` for the branch the worktree was on, whose commits are all on a remote or in the merged pull request by then, and the job directory is deleted. Both must be gone afterwards.

By hand: `git worktree remove .muster/worktrees/issue-<n> && rm -r .git/muster/kiro/issue-<n>`.
