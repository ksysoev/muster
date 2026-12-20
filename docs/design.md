# muster design

This document says where muster is going, so later phases can be planned from the repository alone. The GitHub milestones `Muster: 1` to `Muster: 5` carry the same direction in short form. Keep the two consistent.

Back to the [README](../README.md).

## The problem with the `work-backlog` skill

muster does what the `work-backlog` skill (`skills/work-backlog/` in `ksysoev/dotfiles`) does today. The skill works, but its design limits it:

- **An LLM makes the decisions.** A model follows prose to decide what to start, when a PR may merge and when a worker is stuck. The same situation can produce different decisions, and a mistake cannot be reproduced or tested.
- **State sits in loose files.** Progress is spread over notes files and shell scripts. There is no single record of what happened, so resuming after a crash depends on what the model reads back.
- **GitHub and Claude Code are hard-wired.** Another ticket system, forge or agent means rewriting the skill.
- **There is no UI.** The only view of a run is the model's own output.

## Principles

1. **Observe, decide and act are separate.** Observing (reading trackers, forges, workers and the clock) produces events. Deciding is a pure function of events. Acting executes commands.
2. **Replaying the same event log gives the same commands.** Every decision can be reproduced and tested without the outside world.
3. **Plugins report facts and never decisions.** A tracker says "this issue has label `needs-triage` and is blocked by #4". Core decides what that means.
4. **LLM output is an input recorded as an event, never control flow.** If an advisor classifies an issue or drafts an answer, the result is stored as an event and the reducer treats it like any other fact.
5. **muster never answers a permission prompt.** Approving a tool call is the user's decision. No command, endpoint or advisor can do it.
6. **The CLI is a client of the API.** Once the API exists, the CLI has no powers a frontend lacks.

## Architecture

The core is a pure function:

```
Reduce(state, event) -> (state, commands)
```

Everything that touches the world sits behind a port, an interface the core defines:

| Port | Responsibility |
|---|---|
| `Tracker` | Lists and reads tasks, comments on them, moves them between states. GitHub issues first. |
| `Forge` | Reads pull requests and their checks, and merges them. GitHub first. |
| `Runtime` | Starts, observes, messages and removes workers, and keeps their notes. Claude Code background sessions first. |
| `Advisor` | Optional LLM help for triage and for answering worker questions. Absent in phase 1. |
| `Store` | Appends events and replays them. A JSONL file first. |
| `Clock` | Time, so that timeouts and stall detection can be tested and replayed. |

A run is a loop:

```mermaid
flowchart LR
    Ports[Tracker, Forge, Runtime, Clock] -->|observe| Log[(Event log)]
    Log --> Reduce[Reduce]
    Reduce -->|commands| Exec[Executor]
    Exec -->|act| Ports
    Exec -->|results as events| Log
```

Observations and command results are appended to the log. The reducer reads events and returns the new state and the commands to run. The executor runs the commands through the ports and records what happened as further events.

Most commands run in the loop, one after the other. Two can take minutes: keeping a worker's notes, which waits for the session's turn to end, and looking for the session of a start that was cut short. They run beside the loop, so the other workers are still watched and free slots are filled meanwhile. When one ends, the loop records what it found; only the loop changes the state and the log. A result whose purpose is over by then, for example notes of a cleanup skipped because the pull request was closed, is dropped. When muster stops, these calls are canceled and nothing is recorded, so the next run asks for them again.

### Command idempotency and crash recovery

Each command has a stable ID derived from the state that produced it, for example the issue number and the attempt. The executor records that a command started and that it finished. After a crash, muster replays the log and finds commands that started and did not finish. It re-runs them, so every port operation must be safe to repeat or must be able to check whether it already happened (for example, look for an existing PR before opening one). A command that cannot be checked is reported to the user and not guessed.

Starting a worker works like this: `worker_starting` is recorded before `claude` is asked, and `worker_started` with the session id after it. When a run is resumed and the log ends in between, the reducer asks to look for the session (`find_worker`), never to start one: what is ready is not known before the backlog is read. The runtime looks for a session with the worker's name, started since `worker_starting`, for as long as that launch may still be going on (2 minutes from its start, and at least once). A session that is found is adopted. If there is none, the worker is forgotten (`worker_start_failed` with the kind `no_session`), and the issue is started like any other if it is still next in the fresh backlog. If the sessions cannot be listed, nothing is recorded and the next run looks again.

A launch that fails, times out or prints no session id is followed by the same search, for up to 30 seconds unless `claude` refused clearly. If `claude` made the worktree but no session is found, or the sessions cannot be listed, no failure is recorded. A run with other workers or pull requests to watch looks for the session again at every round, and the worker takes up its slot meanwhile; any other run ends with an error, and the next one looks for it.

Merging works the same way: `merge_started` is recorded before GitHub is asked and `merge_finished` after it. When a run is resumed, the merge gate looks at every waiting pull request anew, so one that was merged meanwhile is not asked for again, and the `merge_started` in the log tells that the merge, and the branch to delete, was muster's. The branch is deleted with a command of its own (`delete_branch`), which a resumed run asks for again until its outcome is recorded.

Cleaning up a finished worker is a chain of commands that are safe to repeat: check the pull request, keep the notes, remove the worker. Each result is an event and leads to the next command. A resumed run starts an unfinished chain again from the first step: notes that are already copied are recognized by comparing them, and a session that `claude` no longer lists counts as removed.

The engine tries each event of its own on the state before it appends it, because an event the reducer rejects would make the log impossible to load.

## Storage

- State is an **append-only JSONL event log**, replayed into memory at startup. The `Store` port appends events and streams them back.
- **One writer** at a time, guarded by a file lock next to the log. A second process fails at startup instead of interleaving writes.
- **No database and no cgo.** The binary builds with `CGO_ENABLED=0`.
- Phase 1 keeps the log at `$XDG_STATE_HOME/muster/<repo-slug>[-<milestone-slug>]-<hash8>/events.jsonl`, with `~/.local/state` when `XDG_STATE_HOME` is unset or not an absolute path. Running `muster run` again resumes from it.
  - A slug lower-cases the text and turns every run of characters other than `a-z` and `0-9` into one `-`, and is cut to its first 64 bytes (without a trailing `-`) so that long milestone titles still give a valid file name. The repo slug is of `owner/repo`, so `ksysoev/muster` becomes `ksysoev-muster`.
  - `hash8` is the first 8 hex digits of the SHA-256 of the lower-cased `owner/repo`, a zero byte and the full milestone. Slugs alone collide (`a-b/c` and `a/b-c`, milestones that differ only in punctuation, or long ones that differ only after the cut); the hash keeps every run in its own directory while the name stays readable.
  - The same repository and milestone always give the same directory. The repository is compared ignoring case, as GitHub does; the milestone is compared exactly, after trimming spaces.
  - Every command derives the repository and the milestone the same way, so `muster run` and `muster status` find the same directory. Without a repository argument it is the `origin` remote of the current directory. The milestone in the directory name is always the title: a milestone given by number is first looked up through `gh` (an exact title wins over a number). A title needs no lookup, so `muster status` works offline unless the milestone is given by number.
  - A run survives a rename of its repository or milestone on GitHub (or a transfer of the repository); the layout and the key stay as they are. A run records the repository's GitHub ID (`repo_id`) and, for a milestone run, the milestone's number (`milestone_number`) in its configuration; both are optional, so the schema version stays 1. When no directory has an event log for the current names, `muster run`, `muster status` and `muster answer` ask `gh` for the repository's ID and the milestone's number and look through the run directories for a log with the same IDs. On a match the run is resumed or shown in its old directory, nothing is moved, and muster prints the old and the new names. With several matches the one with the latest event is used and the others are listed, so that the user can remove them. A lookup is needed only on a miss, so `muster status` with the current names stays offline. When `gh` fails, `muster run` starts a new log as before and `muster status` says `No run yet` and that a renamed run could not be checked. A run whose log has no IDs (written before they were recorded) is not found after a rename. A backlog read whose recorded milestone title matches no milestone reads the milestone by its recorded number, so a run goes on after the milestone is renamed.
- **Each line is one event**, a JSON object: `v` (schema version, 1), `seq` (1, 2, 3… without gaps), `time` (RFC 3339 in UTC, from the injected clock), `type` (for example `run_started`) and `payload` (an object whose shape depends on the type). An append writes the whole line in one write and syncs the file before it returns.
- **Loading is strict.** A line in the middle that is not a valid event, an unexpected sequence number (a gap, a repeat or a step back), or an unknown or missing schema version stops loading with an error that names the line number. The only repair is for a crash during a write: a last line that is not valid JSON, whether or not its newline reached the disk, is ignored with a warning (a last line that is valid JSON but not a valid event is still an error). The writer cuts it off the file, with a warning, when it opens the log, so the next event continues the sequence; a last line that is complete but lacks its newline is kept and gets one.
- **A run belongs to its checkout.** The log's location and key do not depend on the clone, so a second clone of the repository finds the run of the first. To keep a worker's worktree from being looked for in the wrong clone (and the worker reported as removed), a run records the main checkout it was started in as the optional `checkout` of its configuration (schema version stays 1). A linked worktree counts as its clone's main checkout. `muster run` and `muster answer` from another checkout refuse, naming the bound one, as long as that directory is still a clone of the repository; `muster run` refuses before it writes an event. `muster status` only reads the log, works from anywhere and shows the checkout. A log without a checkout is adopted by the first checkout that resumes it. When the bound directory is gone, or is no longer a clone of the repository, `muster run` takes the run over, records the current checkout and prints that the run moved. `muster answer` takes nothing over: it sends the answer as before. There is no way yet to take a run from a checkout that still exists.
- **The lock** is a `flock` on the file `lock` in the run directory, taken without waiting. The holder writes its PID into the file, so a second writer fails at once with a message naming that process. The kernel releases the lock when the process exits, so a crash leaves no stale lock. Readers such as `muster status` never take it, not even for a moment, because a starting `muster run` would fail on it. They can ask the kernel whether somebody holds it (`store.InUse`, `fcntl` with `F_GETLK`), which takes no lock; Linux hides a `flock` from that question, so there the writer takes an open file description lock on the same file as well. Locking needs a Unix system; on other systems opening a log for writing fails.
- **Handing over answers.** Only the process that holds the lock writes the log, so `muster answer` cannot record an answer while `muster run` is going. It leaves the answer as a file in `answers/` in the run directory. The run looks there every second, between its other looks, takes the file and records what became of it; `muster answer` reads that from the log. A request is taken or withdrawn, never both: whoever creates its claim file first owns it. When no process holds the lock, `muster answer` takes it and does the same itself, after the billing check of `muster run`, as the session it resumes gets the environment of `muster answer`.
- `muster status [owner/repo] [--milestone]` replays the log and prints the run's repository, scope, start time, whether it is running or finished, and the open attention items. A log without a closing `run_finished` does not say whether the process is still there, so for such a run, and only for that line, status also asks whether the lock is held. If it is not, and the log did not grow meanwhile, the process died (killed, out of memory, power loss): the run is shown as stopped without finishing, with the time of its last event. If the lock cannot be checked, the line says `unknown`.
- **The status table and the final report** are written from the state alone (`pkg/cmd/table.go`, `final.go`), so `muster status` prints the table a running `muster run` printed, and prints it after the run ended. One row per worker: issue and title (kept with the worker, as an issue that is closed leaves the backlog), session, phase (the worker's `step`, else its agent state, `PR open`, `merged`, `stopped: <reason>`), last activity, pull request with its CI and merge state (`waiting for CI`, `waiting for review`, `waiting for approval`, `waiting for GitHub`, `blocked by GitHub`, `gate unknown`, `held: draft`, `sent back n/2`, `merge failed`, `queued`, `gave up (<kind>)`, `merged`) and what blocks it. Below it come the `queue:` line (ready, blocked with their blockers, waiting for merge, needs triage, needs review, added this run) and, while the run waits for new work, the minutes left. `muster run` prints the table after the one-line messages of every look that recorded events, and every `--update-every` minutes when something but the last activity and the minutes left changed. When the run stops, or on Ctrl-C, it prints the final report: the table of the issues, merged and given-up pull requests, drafts, what still waits and on which merges, what needs the user, failed or stopped workers with `claude attach <id>` and their notes, workers left in place after their notes could not be kept, worktrees left on purpose and, with `--idle-exit`, how long it watched and what started meanwhile (`State.Watch`). The output is plain text: control characters of anything that comes from GitHub or a worker are dropped.
- `muster plan [owner/repo] [--milestone] [--parallel]` reads the backlog through `gh` and records each read as events: one `task_observed` per open issue in scope that is new or changed since the read before (its raw facts, body included: labels, assignees, milestone, open sub-issues, native blockers, closing PRs) and a closing `backlog_observed` (repository, resolved milestone title, current user, every open issue number, the issues in scope and which of them are unchanged). It replays them and derives each issue's status with the pure `core.BuildQueue` (rules in `core.DefaultRules`, ported from the `work-backlog` skill; `core.TextBlockers` reads blockers more strictly than the skill's `backlog.sh` in two ways: a `Blocked by:` / `Depends on:` line also counts the list items that follow it, blank lines between items allowed, and fenced code is ignored completely), then prints the queue. Plan keeps these events in an in-memory store (`store.Memory`) and writes nothing to disk; `muster run` appends the same events to its log.
- `muster run [owner/repo]` adds these events. The reducer answers them with the commands `start_worker`, `find_worker`, `check_pull_request`, `merge_pull_request`, `delete_branch`, `send_fix`, `give_up`, `keep_notes`, `remove_worker`, `send_message`, `wait_for_work` and `finish_run`.
  - `run_resumed` (configuration): the run goes on in a new process. It replaces the configuration, forgets the backlog, which is read afresh before an issue is chosen, and forgets workers that never got a session, so their issues may be tried again. It is valid on a run that is not finished too, after a crash.
  - `issue_changed`: an issue is `new`, `changed` (its derived status, given as `status`) or `gone`, for `gone` with the session of the worker that is still on it, if any. See below.
  - `idle_started`, `idle_expired`: the run waits for new work until the time in `until`, and that time ran out. See below.
  - `worker_starting`, `worker_started`, `worker_start_failed`: the start of a worker. A start fails with the kind `worktree_exists`, which makes the run take the next ready issue, `refused`, which would hit the next issue as well, so nothing more is started and the run ends once its workers have reached their end and no pull request that muster merges can pass without the user, or `no_session`, a start of an earlier process that came to nothing.
  - `worker_observed`: the worker is `working`, `idle` (its turn ended with no question and no result), `blocked` on a permission, a question or a dialog, or `ended` without a result (stopped, failed or gone). Only changes are recorded; another question or prompt is a change. A question is told from the next by its time, that of the worker's last message, and by what it asks (`ask`). A prompt is told by `ask` alone when that is known, as prompts of subagents share that time and it moves while the main session goes on. The price: the same command asked for again between two looks is not announced again; its item is still open. When the text shows up after the prompt did, it is added to the open item, which stays the same one. For a permission, `why` is the last line of the worker's `log.md`, or of its `plan.md`. An end is recorded once two looks in a row find it, because a session can be missing from the list for a moment and an ended worker is final. The event also carries `step`, where the worker is as its notes tell (the last phase `log.md` names, else which of `plan.md` and `brief.md` exist), and `active_at`, the newest time of its transcript, its subagents' transcripts and its notes. They are recorded with a change, and alone when the step changed or `active_at` moved by 5 minutes (`core.ProgressEvery`), so that a working worker does not fill the log. Such an event changes nothing else, the time the worker was seen so included.
  - `worker_finished`: the result the worker wrote, `pr_open`, `stopped` or `failed`.
  - `pull_request_observed`: the pull request of a worker that reported `pr_open` is `open`, `closed`, `merged`, `unknown` (it cannot be read) or `none` (the URL names no pull request of the run's repository). It is recorded when the cleanup of the worker begins and whenever the state changed at a later look, until it is merged or closed. Only an open one is followed by the next step of the cleanup, except that a cleanup that failed is tried once more when the pull request is merged. One that is unknown counts as open in the stop rule. A run that merges records `gate_observed` instead, except for `none`.
  - `gate_observed`: the facts about a pull request that the merge gate needs, or the `reason` why they could not be read. It holds no verdict. It is recorded when the facts lead to another verdict or to a merge. See below.
  - `merge_started`, then `merge_finished`: muster asks GitHub to merge the pull request at the commit `head`, and it was `merged`, `queued` or the request `failed`.
  - `fix_started`, then `fix_delivered` or `fix_failed`: a pull request that failed the merge gate is sent back to its worker (`kind`, `detail`, `attempt` k of 2, `url` and the details `file`). `fix_started` is recorded once the details are in the worker's notes and its `result.md` is set aside, before the message is sent; from then on the worker counts as working again. A `fix_failed` without a `fix_started` before it is a fix that could not be prepared, and nothing was sent; with `gone`, the worker's session is gone and muster gives up. See below.
  - `gave_up`: muster gave up on a pull request, after two fixes, because it was closed without being merged, or because its worker ended while it was to fix it (kind `ended`) or reported that it stopped or failed instead (kinds `stopped` and `failed`) (`kind`, `detail`, `url`). The worker and its worktree stay. See below.
  - `branch_deleted`, `branch_delete_failed`: the branch of a pull request that muster merged. It stays when it belongs to a fork, has other commits than the pull request or is the base or the head of other open ones, which GitHub would close.
  - `notes_kept`: what became of the worker's notes: `kept` (already in the git directory), `copied`, `none` or `failed`. After `failed` the worker is not removed.
  - `worker_removed`, `worker_remove_failed`: the end of the cleanup. A step that failed leaves the worker in place and is tried again when the run is resumed; a pull request that is closed, or was merged before the cleanup began, leaves it there for good. That is so with `--no-merge`; a run that merges may still need the worker, so it cleans up once the pull request is merged, by whomever, and checks nothing before.
  - `run_finished` has the reason `done` (no issue is left to work on), `nothing ready` (issues are left, and nothing in the run can make them ready), `worker not started`, `interrupted` (Ctrl-C, SIGTERM or a closed terminal; workers keep going) or `error`.
  - `provider_degraded`, `provider_recovered`: a read that the run makes again and again failed or timed out, or works again. The reads are `claude agents` (the looks at the workers and at the sessions of starts that are not settled), `gh backlog` and `gh pull requests` (their state and what the merge gate needs). `provider_degraded` holds the `provider` (`gh` or `claude`), the `call`, the last line of the `error`, when the call is made again (`retry_at`) and whether GitHub's rate limit was hit (`rate_limited`). It is recorded for every failure; `muster run` prints a line at the first one of a streak and at its end, and `muster status` lists the calls that fail. What muster knew stays as it was: a failed read is never an empty one, so no issue is gone, no worker has ended and nothing is started on the backlog or merged on the gate before a read works again. Older versions recorded `workers_unreadable` and `workers_readable` for `claude agents`; they are still reduced as `provider_degraded` and `provider_recovered`. Commands that fail (a start, a merge, a deleted branch, a removal, an answer) keep their own events.
  - `attention_opened`, `attention_resolved`: something needs the user, or does not any more. See below.
  - `answer_given`, then `answer_delivered` or `answer_failed`: the user's answer to a question, and whether it surely reached the worker. `answer_given` leads to the command `send_message`. After a crash between the two nobody knows whether the answer arrived, so it is not sent again and the user is told to look; while a process holds the lock, `muster status` says that the answer is being sent. An `answer_failed` with `not_sent` is sure that nothing was sent: the answer is dropped and the question can be answered again. `answer_refused` says why an answer that was handed over was not taken.
- **Attention items** are derived by `core.AttentionChanges` from the state and the time: it compares what needs the user now with the open items, and the engine records the difference after each look. The kinds are `permission`, `question`, `dialog`, `still_blocked` (10 minutes after an answer was delivered), `stalled` (idle for 20 minutes), `no_result` (idle while an open pull request closes the issue; the backlog is read at once when a worker becomes idle, and then every minute), `needs_triage`, `needs_review`, `not_closed` (an issue that is still open 5 minutes after its pull request was merged), `merge_dropped` (a pull request that left the merge queue without being merged), `ci_needs_user` (the checks of a pull request wait for a person, with its URL and the checks; resolved once the verdict moves on), `fix_undelivered` (a fix that may not have reached its worker, with the text to paste, until the worker does something; one that surely did not reach it, until the worker reports a new result; or one that could not be prepared, while its pull request waits; a permission, question or dialog of the worker is shown instead while it lasts), `gave_up` (a pull request muster gave up on; it stays open for the rest of the run), `workers_unreadable` (`claude agents` failing for 5 minutes while a worker is watched) and `github_unreadable` (calls of GitHub failing for 5 minutes; one item for a streak, whichever calls fail in it). Both are resolved when the calls work again. What muster cannot know leaves the items as they are: those of issues until a resumed run has read the backlog, and those of workers while their states cannot be read. So an item is announced once, also when the run is resumed. The time in which muster did not run does not count as idle or unreadable, unless an item for that was open already. The notify command is the CLI's and never in the log, as it may hold a secret.
- **Answering.** `core.CheckAnswer` decides whether an answer may be given, after a fresh look at the worker: only to a plain-text question, only once (unless nothing was sent), and only to the question the user saw. A permission prompt and a dialog are always refused.
- An issue with a worker in the log is never started again in that run, whatever became of the worker.
- **Scheduling.** While fewer than `parallel` workers are active, the reducer asks for one start, of the first ready issue of the queue that had no worker. The event that records the start leads to the next decision. A worker takes up a slot from `worker_starting` to its end; one whose pull request waits takes none.
- **Looks.** The engine looks at the workers every 30 seconds, at the waiting pull requests every minute and at the backlog every 5 minutes, in this order, and executes the commands of one look before the next. A worker's end and a merged or closed pull request make the backlog stale: it is read at once, and nothing is started or finished on it before. After a merge it is read every minute until GitHub has closed the issue, for at most 5 minutes. A read that fails never looks like an empty backlog. A look at the pull requests counts as a failed call of `gh pull requests` only when none of its reads worked or one hit GitHub's rate limit; a pull request that cannot be read while others can is left as it is. The look gets 1 minute, and one that runs out of it, or hits the rate limit, ends at that pull request, with which the next look begins. Every `gh` and `claude` call has a time limit (1 minute for `gh`, 2 minutes for `claude` when the caller sets none). A call that failed is made again after the poll interval, counted from the start of the failed call, and after twice as long each time it fails again, up to 5 minutes; the looks at the workers and at the sessions of starts are one call. While `claude agents` waits, the results that workers wrote are still read from their notes. A streak of a call that is no longer needed still ends: once no worker is watched, `claude agents` is called when it is due to find out whether it works again, and `gh pull requests` counts as working again once no pull request waits. When `gh` says that GitHub's rate limit is hit, no call of GitHub is made before the reset that `gh api rate_limit` tells for the limits muster uses (`core` and `graphql`), or for 5 minutes when it tells none. After 7 failures in a row, about a quarter of an hour, a run with no worker and no pull request to watch ends with an error, unless it waits for new work.
- **The merge gate** is `core.Gate`, a pure function of the facts in `gate_observed` and the time of the event, ported from the `work-backlog` skill. The first verdict that applies wins: `unknown <reason>`, `merged`, `closed`, `draft`, `conflict <base>`, `changes-requested`, `red <checks>`, `pending ci <checks>`, `behind <base>`, `pending approval <checks>`, `pending review`, `pending mergeable`, `pending blocked`, `pass <sha>`.
  - A check is `pass`, `fail`, `pending` or `needs_user`. `needs_user` is an ACTION_REQUIRED conclusion (a workflow run that waits for a maintainer's approval) or a CANCELLED one that no later run of the same check replaced (a replaced one is ignored). TIMED_OUT, STARTUP_FAILURE and every conclusion muster does not know stay `fail`, as the worker may have caused them. `fail` wins: with a failure and a `needs_user` check the verdict is `red`. While other checks run it is `pending ci`. If checks that wait for a person are the only reason the pull request cannot pass (it is not behind its base), the verdict is `pending approval <checks>`: it is not sent back, no fix attempt is used, `muster status` says `waiting for approval`, and the attention item `ci_needs_user` names the URL and the checks. Once someone approves or runs the checks again, the gate goes on as usual. muster never re-runs CI. This differs from the skill's `gate.sh`, which counted these conclusions as red and so sent the pull request back. Events recorded before `needs_user` existed hold `fail` for them and replay as `red`.
  - Required checks count, and when no check is required all of them do. When none is required, more may be on their way, so nothing passes within 2 minutes of the last change of the pull request; it is `pending ci` until then. One without any checks is so for 15 minutes while its base branch has some.
  - Without review rules, a reviewer's latest review that is more than a comment counts. Changes requested before the head commit was made are `pending review`.
  - All facts come from one GraphQL request, so they are about one commit. A workflow, known by its id and the event, that was triggered more than once has several check suites. A check of an earlier one is left out when it was canceled, or when a later one has a check of that name that was not skipped; every other check counts. Checks of one name in one suite are different jobs, as GitHub lists a job that was run again once. The latest run of a workflow is a check of its own, named after the workflow: pending while it is unfinished, as it may have no jobs yet, and failed when it did not succeed and no job says so, such as for a broken workflow file or one that waits for an approval.
  - A worker's result is text that a model wrote, so this is checked before anything else, whatever the state of the pull request: one that someone else than the current user opened, that closes issues but not the worker's, or that was opened more than 5 minutes before the worker was asked for is `unknown <reason>`, and the worker's pull request becomes `none`. The run does not wait for it, never merges it and leaves the worker in place. An open pull request that closes the issue is still waited for, as for a worker that reported none.
- **Merging.** `core.GateNews` says whether a look is worth an event, with the function that reduces it, so both agree. On `pass` the reducer asks for the merge; after a failure it does so when the verdict changed or 10 minutes have passed, also across a resume. A request of a process that ended counts as under way for 5 minutes, as its gh may still be running. A pull request in a merge queue or with auto-merge on is never asked for. One that muster queued and that is off the queue for 2 minutes without being merged was dropped, and is the user's from then on. A verdict that leads to a merge ends the look at the pull requests, so the next one is judged after that merge, and only one merge runs at a time. `core.Unblocks` names the issues that a merge unblocks. To know them, nothing is merged before a resumed run has read the backlog.
- **Fix loop.** When the gate says `red`, `conflict` or `changes-requested`, the reducer asks for `send_fix`, at most twice per pull request (`core.MaxFixes`); the third time it asks for `give_up`. `behind` is sent back as well, without using an attempt. A pull request that is closed without being merged is given up on at once. Nothing is sent back in a `--no-merge` run, for a pull request in GitHub's merge queue or dropped from it, or for one that is not the worker's. The engine first waits, for up to 2 minutes, until the worker's turn has ended; if it does not, nothing is written or moved and the fix could not be prepared. A worker whose session is not listed at all (that is not waited for), or whose job directory is gone, is given up on at once, with kind `ended`: no fix can reach it. Then it writes the details (what the verdict tells: the failed checks or the base branch, and how to find out more; for `red`, after the failed checks, the last 40 lines (each cut at 300 characters) of the failed log (`gh run view --job <id> --log-failed`) of each of the first 3 failed GitHub Actions jobs, one section per job, kept when another log could not be read, which adds a line; for `changes-requested`, the latest review of each reviewer when it requests changes, with author, time and body up to 2000 characters, and the inline review comments made on the head commit, or the newest 20 when there are none, each as `path:line` and a body up to 1000 characters; the bodies are written as code blocks so that they cannot forge headings; text from GitHub has its control characters stripped) to `merge-fix-<k>.md` in the worker's notes (`merge-fix-behind-<j>.md` for `behind`), renames `result.md` to `result.<k>.md` (`result.behind-<j>.md`), records `fix_started` and sends the message the way an answer is sent: `PR <url> failed the merge gate (<kind>, attempt k/2). Details: <file>. Fix it, push (no force-push), wait for CI, then write result.md again as your last step.` (for `behind`: `PR <url> is behind <base>: no fix attempt used (<k> of 2 so far). Details: <file>. Bring it up to date, push …`, with details headed `# PR <url> is behind <base>`) The logs and reviews are read through `Forge.ReadFixContext` by the `send_fix` executor and written only into the details file: they are not recorded in the event log, since the file is a hand-off to the worker and no decision depends on it, so replay is unchanged. A part that cannot be read (a `gh` error, a rate limit, expired logs) does not stop the fix: the file keeps its usual pointers (`gh pr checks`, `gh pr view --comments`) and adds a line saying which part could not be read. The worker takes a slot again, without waiting for a free one, and its new `result.md` (one older than `fix_started` does not count) is a `worker_finished` like the first, after which the gate looks at the pull request anew. A fix that may not have reached the worker, also one that a process was sending when it ended, is not sent again: the user gets an attention item with the text to paste (`claude attach <id>`), the attempt counts, and while the stopped session waits for it, it counts as idle and not as ended. The item is resolved once the worker does something, or, for a message that surely did not reach it, once the worker reports a new result. A fix that could not be prepared is tried again when the verdict changes, 10 minutes later with the same verdict, or when the run is resumed. A worker whose session ends while it is to fix its pull request (from `fix_started` until a new result) is given up on, with kind `ended`; one whose new result is `stopped` or `failed` likewise, with that kind. A run resumed with `--no-merge` drops a give-up that was not recorded yet, and checks the pull request instead. `gave_up` leaves the pull request to the user: the run does not wait for it, an issue that it blocks does not move, and the worker is kept.
- **The stop rule** is `core.Remaining`. The run goes on while a worker is active or being put away, an issue is ready, a pull request of the run is neither merged nor closed, GitHub has yet to close the issue of a merged one, or a blocked issue waits only on issues of this run that can still close. GitHub gets 5 minutes to close an issue: one that is still open in a read 5 minutes after its merge was seen was not closed by it. It needs the user, and what it blocks stays blocked. Blockers that failed, that muster does not work on or that are outside the queue do not move. A worker that reached its end without reporting a pull request counts as waiting for one while an open one closes its issue, unless muster gave up on its pull request.
- **Backlog changes** are derived by `core.BacklogChanges`: it compares the backlog with the status of every issue the run has seen (`seen` in the state), and the engine records the differences after each read. Reducing `issue_changed` updates what was seen, so a change that a crash kept from being recorded is found by the next read. The first read of a run only fills `seen`. A resumed run keeps it, so it reports what changed meanwhile. Issues with a worker in the log, also one that could not be started, are followed silently, except that one which is gone while its worker is active is reported once.
- **Waiting for new work.** When the stop rule holds and `idle_exit` is not 0, the reducer asks for `wait_for_work` instead of `finish_run`, and the engine records `idle_started` with the deadline. Nothing else changes: the backlog is read every 5 minutes and what is ready starts. `worker_started`, or a read that finds a pull request to wait for, ends the wait, and the next time the stop rule holds a full one begins. Once the deadline has passed, and no worker is being started, the engine records `idle_expired`, which makes the backlog stale, so it is read once more before the run finishes. A backlog that cannot be read does not end a run that waits, and the failures during the wait do not count once it is over. A resumed run goes on with the same deadline, unless the run had come to its end by itself or `idle_exit` is another one now.
- Snapshots (to avoid replaying a long log) and other stores can be added later behind the `Store` port, without changing the core.

## Plugins

From phase 3, trackers can be plugins: out-of-process programs that speak **JSON-RPC 2.0 over stdio**. The built-in GitHub tracker implements the same interface, so it is the first test of the contract.

### Tracker contract (v1)

| Method | Purpose |
|---|---|
| `initialize` | Exchange protocol version and capabilities, pass configuration. |
| `list` | Return the tasks of the backlog. |
| `get` | Return one task with its details. |
| `comment` | Add a comment to a task. |
| `transition` | Move a task to another state, for example by changing labels. |
| `watch` (optional) | Stream changes, so core need not poll. |

### Task facts

A task is a set of raw facts: an ID, a title, a body, the tracker's own state, labels, the IDs of the tasks that block it, a milestone or group, and timestamps. A tracker does not say whether a task is ready.

### Why core maps facts to states

Core turns facts into states such as ready, blocked and needs-triage, using rules in configuration. Two reasons:

- The decision logic stays in one pure, tested place, as principle 3 requires. A plugin author cannot change when a task is started.
- Labels differ between teams. With the mapping in config, one plugin serves every convention.

A plugin that fails or times out is reported as a failure and never as an empty backlog, so a broken tracker cannot make muster conclude that all work is done.

## API

From phase 2, `muster serve` hosts runs and exposes a local API:

- **HTTP+JSON on a Unix socket** with mode 0600. Optional TCP is protected by a bearer token.
- **Server-Sent Events** for changes. A client reads a snapshot that carries a sequence number, then opens the event stream from that number. A client that disconnects resumes from its last sequence number and misses nothing.
- **An OpenAPI spec is the source of truth.** Server, CLI client and frontends follow from it.
- **Actions:** start a run, change `parallel`, pause, resume, stop after the current wave, skip an issue and answer a worker's question.
- **No endpoint approves a permission prompt** (principle 5).
- The CLI is an API client. `muster run` and `muster status` talk to the daemon the same way a Neovim plugin does.

## Frontends

The first planned frontend is a Neovim plugin (phase 4) on top of the API:

- a **statusline** component, for example `3 running · 1 waiting for CI · 2 need you`;
- a **panel buffer** with the status table;
- **actions** on the item under the cursor: open the PR, run the attach command in a terminal, answer a question, skip an issue.

## Package layout

The layout follows the author's Go template (`ksysoev/go-templ`, `http_api`): cobra, viper, `log/slog`, mockery and golangci-lint v2. Packages marked "planned" do not exist yet and may move as phase 1 is built.

```
cmd/muster/         entry point
pkg/cmd/            cobra commands, configuration, logging
pkg/core/           state, events, commands, Reduce and the ports
pkg/core/replaytest replays event logs against golden files in tests
pkg/store/          JSONL event log and file lock, and an in-memory event log
pkg/engine/         the loop of a run: records events, lets core decide, executes commands
pkg/observe/        reads through the ports and records what it reads as events
pkg/tracker/github/ Tracker on top of gh
pkg/forge/github/   Forge on top of gh
pkg/runtime/claude/ Runtime for Claude Code background sessions
pkg/api/            (planned, phase 2) HTTP handlers, OpenAPI spec and client
pkg/plugin/         (planned, phase 3) plugin host and Go SDK
docs/               this document
```

## Phases

### Phase 1: local orchestrator

A foreground `muster run`, matching the `work-backlog` skill. It reads a repository's backlog, runs up to `--parallel` Claude Code workers (`claude --bg --worktree` running `/implement-issue <n>`), merges passing PRs, sends failing PRs back to their worker twice, and shows progress through `muster status`. Delivers the event log, the reducer, the GitHub and Claude Code adapters, the merge gate and the attention items.

**What phase 1 leaves out on purpose:**

- the daemon and the API;
- plugins;
- the advisor: issues labeled `needs-triage` are never started and are shown to the user, and every worker question goes to the user;
- overlap detection between parallel issues.

### Phase 2: daemon and API

`muster serve` hosts runs and the API described above. The CLI becomes an API client. Delivers the OpenAPI spec, the snapshot and event stream, and the run actions.

### Phase 3: plugin host and tracker protocol

The JSON-RPC plugin host, a public Go SDK, a protocol document with JSON Schema, `muster plugin test` conformance checks and one example plugin. The built-in GitHub tracker moves onto the same interface.

### Phase 4: Neovim plugin

The statusline, panel buffer and actions described under Frontends, built on the phase 2 API.

### Phase 5: more runtimes and advisors, forge plugins

The `Advisor` port (LLM triage and answers, recorded as events, with `advisor: none` available), further runtimes such as Codex and Kiro CLI, and forges such as GitLab through the plugin mechanism.
