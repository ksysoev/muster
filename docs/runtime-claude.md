# Claude Code runtime: what a background session lets muster see and do

Result of the spike in issue #3. All observations are from Claude Code **2.1.337** on macOS (arm64), with the `haiku` model, in a throwaway repository with `--worktree` sessions started by `claude --bg`. Nothing here is documented behavior of Claude Code; it is what the installed CLI did. A later version can change it, so the runtime adapter has to treat each answer as something to verify at startup or to fall back from.

Reference implementation: `skills/work-backlog/scripts/` in `ksysoev/dotfiles` (`launch.sh`, `lib/agent.sh`, `pending.sh`, `lib/notes.sh`). Where this document does not say otherwise, the skill's rules hold.

## 1. Delivering a message to a worker

Command tried: `claude --bg --resume <sessionId> "<message>"`.

| Session when the message is sent | Result |
|---|---|
| Finished (`state: done`) and its row **has a `pid`** | Not delivered to it. muster prints `note: session <id> is already running in the background, so this started a copy as <new-id>`. The copy has a **new id**, runs in the **main checkout** (`cwd` is the repository root, not the worktree), and shows up as a second row. |
| Working (`state: working`) | Same: a copy with a new id and the repository root as `cwd`. |
| Blocked on a permission prompt | Same: a copy. |
| **Stopped** with `claude stop <id>` (row has no `pid`) | Delivered. Output: `note: woke session <id> with its saved options (--name, --permission-mode, --model)`. Same id, same `sessionId`, same worktree (`cwd` is `.../.claude/worktrees/<name>` again), the transcript gets a new user entry and a new assistant reply, and `state` returns to `done` when the turn ends. |
| Gone (`claude rm`) | Not tried. `claude rm` deletes the worktree and the job directory, so there is nothing to continue in. |

Findings that follow from this:

- A session that finished its turn is not "idle and free". Its process stays alive and its row keeps a `pid` (observed for more than 20 minutes: pid 2638 was still the `claude bg-spare` process). While the row has a `pid`, `--resume` makes a copy. Sessions that finished days ago (rows with no `pid`) are the ones that resume under their own id. What clears the `pid` by itself was not found; `claude stop <id>` clears it at once.
- `claude stop <id>` keeps the conversation and the worktree (`worktree kept at ...`) and prints `stopped <id>`. A `done` row stays `done`; a blocked or working row becomes `state: stopped`.
- The copy is harmful: it works in the main checkout, not the worktree, and the original keeps its own transcript. muster must never `--resume` a row that still has a `pid`.
- The woken session keeps its saved options (`--name`, `--permission-mode`, `--model`). Options given on the resume command were not needed. `--append-system-prompt` is saved too, though claude does not name it: `respawnFlags` in the `state.json` of a real job (2.1.348) holds `--name`, `--permission-mode`, `--append-system-prompt` and `--model`.
- `claude --bg --resume <id>` takes the `sessionId` (full UUID). Output ends with `backgrounded · <id> · <name>`; `claude agents --json` lists the session under the same short `id` as before.
- Not tried, to save plan quota: resuming a session that was stopped while it was blocked on a permission prompt, or while it was working. In both cases the transcript ends with a tool call that has no result. A runtime that sends a message to a stopped, blocked worker has to verify that on first use.

### Decision

**Supported delivery method:** `claude stop <id>`, then `claude --bg --resume <sessionId> "<message>"`, then check the output for `woke session <id>`. If the output says `started a copy as <new-id>`, treat the delivery as failed: `claude stop` and `claude rm` the copy (it is a plain session with no worktree of its own), then use the fallback.

Rules for the runtime:

1. Send only to a worker whose turn ended (`state` is `done`, or `blocked` with no `waitingFor`, the plain-text question case). Never to a `working` worker, and never to one blocked on a permission prompt or a dialog.
2. Stop first, so the row has no `pid`. If `claude stop` fails, use the fallback.
3. After the resume, read `claude agents --json --all` and confirm that the same `id` is back with the same `cwd` (the worktree). Record the delivery as an event only then.

**Fallback** (the delivery is refused, the copy was started, or the CLI behaves differently from 2.1.337): an attention item with the message text and the command `claude attach <id>`, as the issue says. The user pastes the text there.

### What the runtime does

`SendMessage` (`pkg/runtime/claude/send.go`) follows these rules. It refuses a session whose `cwd` is neither the checkout nor the worktree of the worker, before it stops anything. It also checks that the last message is still the question that the user answered, resumes a row only once it has no `pid`, and waits up to 30 seconds for the row to be back with a `pid` in the worktree or a directory below it. Up to a failed `claude stop` nothing is sent, and the error says so (`core.ErrNotSent`): the question can be answered again. From the resume on, the answer may have arrived. That confirmation decides, not the text claude printed, also when claude did not answer in time. Only when claude exits with an error must its output say `woke session <id>` as well, since the user may have attached to the session. The message begins with `The user's answer to your question:`, so that an answer is never read as a flag or a slash command.

`SendFix` sends the message of the fix loop with the same steps, to a session whose turn ended, whatever its last message is, and without an intro: the message begins with `PR `. A session that still does something is left as it is (`ErrBusy`, with `core.ErrNotSent`). Before it, `PrepareFix` waits, for up to 2 minutes, until the session has ended its turn, and else fails with `ErrBusy` (and `core.ErrNotSent`) before it touches anything; a session that is not listed fails at once with `ErrNotListed`. That error, and the one for a job directory that is gone, also wrap `core.ErrWorkerGone`, so that muster gives up on the pull request instead of trying again. A stopped session counts as waiting for the user to paste the fix only when muster may have stopped it (a delivery that failed after the session was stopped); with nothing sent, the user stopped it, and it is reported as ended. Then it writes the details file in the notes that the result is read from (the skill's directory of the issue in the job directory when there are none yet; nothing without a job directory), through a temporary file and a rename, and renames `result.md` to the name it is given; a file already there under that name is set aside first, and a `result.md` that is gone was renamed before, so it is safe to repeat. A worker that was sent a fix whose delivery failed and whose session is stopped is reported as idle: it waits for the user to paste the message. So is one whose turn is over and whose last message, also a question, is older than the fix.

A delivery that fails during or after `claude stop` leaves a session that may be `stopped`. While its question has an answer that did not arrive or was not sent, the runtime still reports it as blocked on the question and not as ended: `claude attach <id>` wakes it. A session that the user stops by hand then looks the same, so the worker keeps its slot until its session is removed: `claude rm <id>` gives it up.

## 2. What `claude agents --json --all` reports

`claude agents --json` prints active sessions (interactive and background) as a JSON array. `--all` adds sessions that are stopped or finished long ago. Without `--all`, finished rows that still have a `pid` are listed; stopped ones are not.

Fields seen on a background row: `id` (8 hex chars, what `attach`, `logs`, `stop`, `rm` take), `sessionId` (full UUID, used for `--resume` and the transcript file name), `name`, `cwd`, `kind` (`background` or `interactive`), `startedAt` (ms since epoch), `pid` (present only while a process holds the session), `status`, `waitingFor`, `state`. An interactive row has `status` and no `state`.

| Situation | `state` | `status` | `waitingFor` | `pid` | Fixture |
|---|---|---|---|---|---|
| Working (a Bash tool call running) | `working` | `busy` | absent | yes | `agents/working.json` |
| Waiting for a permission prompt | `blocked` | `waiting` | `permission prompt` | yes | `agents/permission.json` |
| Asked a plain-text question and ended the turn, seen by a worker run under a coordinator | `blocked` | `idle` | absent | yes | `agents/question-blocked.json` |
| Asked a plain-text question and ended the turn, in my own run | `done` | `idle` | absent | yes | `agents/question-done.json` |
| Finished its turn | `done` | `idle` | absent | yes | `agents/done.json` |
| Stopped with `claude stop` | `stopped` (or `done`, if it was already done) | absent | absent | no, and `cwd` is the repository root | `agents/stopped.json` |
| Its process killed with `kill -9` while a Bash tool call ran (2.1.348) | `done` | absent | absent | no | none |
| Gone (`claude rm`) | no row | | | | `agents/gone.json` (a list that lacks the id) |

Notes:

- **A killed process does not leave a `working` row.** Tried with Claude Code 2.1.348 (issue #34): a background session ran `sleep 600`, its row was `working`/`busy` with `pid` 37417 (the process was `claude bg-spare ...`). After `kill -9` on that pid, the next `claude agents --json --all` (8 seconds later, and unchanged for 32 seconds) showed `state: done`, no `pid`, no `status`, and `state.json` said `done`. So `observe` needs no rule for a `working` row without a `pid`: a row that lost its process is `done` with no `pid`, which `observe` already ends as stopped. Not tried: a reboot, and a kill of a process other than the one the row names. The session's own `state.json` claimed the `sleep` ran its full 10 minutes, so the daemon may have restarted the work; the row is what matters here.
- **What tells the states apart.** `state` separates working, blocked, done and stopped. `waitingFor` is set only for a permission prompt in my runs. The skill's `lib/agent.sh` also treats `sandbox request`, `worker request` and `goal proposal` as permission-like and any other value as a dialog (the question tool); those were not provoked here. A blocked row **without** `waitingFor` and a done row can both be a plain-text question: only the last assistant message tells (section 3).
- **Question rows differ between runs.** A worker started by a coordinator session was classified `blocked` with `status: idle` and no `waitingFor`, with `needs` set in its job state (below). My worker under `--permission-mode auto` with the same `QUESTION:` convention ended as `done`. The runtime cannot rely on `state` alone: it applies the rule from `lib/agent.sh` (a `done` or `blocked`-without-`waitingFor` row whose last assistant text has a line starting with `QUESTION:`).
- **`stopped` row.** It has no `pid`, no `status`, and `cwd` is the repository root. The worktree is still there; take its path from `state.json` (`worktreePath`) in the job directory.
- **Gone.** After `claude rm <id>`: no row in `--all`; `claude logs <id>` prints `No session matching '<id>'. Run 'claude agents' to list running sessions.`; the job directory `~/.claude/jobs/<id>/` and the worktree are deleted; the transcript stays under `projects/` (`claude --resume` lists it). `claude logs` for a stopped session prints `session not found ... it may have already ended`.
- **Trust and permission mode are checked at start.** `claude --bg` in a directory that was never trusted exits 1 with `Workspace not trusted. Run `claude` in <dir> once and accept the trust prompt, then retry.` Trust is **not inherited** from a parent directory that is trusted. `--permission-mode bypassPermissions` with `--bg` exits 1 with `--bg with bypassPermissions requires accepting the disclaimer first. Run `claude --dangerously-skip-permissions` once interactively.` The startup checks of `muster run` (issue #7) should name both.
- **Argument order.** `--allowedTools` swallows a following positional argument as one of its values (`"..." was read as a value of --allowedTools, not as a prompt`). The runtime puts the prompt before such flags, or after `--`.

### The job state file

Each background session has `~/.claude/jobs/<id>/state.json` (and `timeline.jsonl`, one line per state change). It is richer than the agents row:

| Situation | `state.json` |
|---|---|
| Working | `state: working`, `detail` (what it is doing), `inFlight.tasks` > 0 while a tool runs, `needs` absent |
| Permission prompt | `state: working` (!), `tempo: blocked`, `needs: "approve Bash: <command>"` |
| Plain-text question, blocked | `state: blocked`, `needs` and `needsAsk.text` hold the question; `timeline.jsonl` has `text` with the full message |
| Done | `state: done`, `output.result` holds the final message |

`state.json` is internal to Claude Code. It is useful as a second source for the `needs` text, but the agents row and the transcript are the documented surfaces; the runtime should not fail when the file is missing or has other fields. Fixtures: `state/*.json` (redacted, without `respawnFlags` and the transcript offsets).

## 3. Reading the last assistant message and a pending permission prompt

- **Transcript.** `${CLAUDE_CONFIG_DIR:-~/.claude}/projects/<cwd-with-slashes-as-dashes>/<sessionId>.jsonl`, one JSON object per line. The directory name is the worktree path with `/` and `.` replaced by `-`, so find the file by globbing `projects/*/<sessionId>.jsonl`, as `agent_transcript` does. A resumed session keeps writing the same file.
- **Last assistant message.** The last line with `type == "assistant"` and `isSidechain != true`; its text is the `text` blocks of `message.content[]`. Other line types (`attachment`, `permission-mode`, `file-history-snapshot`, ...) sit between them, so filter, do not take the last line. A plain-text question is a last assistant message whose text has a line starting with `QUESTION:` (after spaces, `#`, `*`, `_`). Fixture: `transcript/question-done.jsonl`. Note the harness changes a worker's tool calls too: in that fixture the worker's compound `$(git rev-parse ...)` command was refused inside a worktree session and the worker had to split it.
- **Pending permission prompt.** The transcript ends with an assistant `tool_use` entry (`name`, `input.command`) that has no matching `tool_result` yet. The prompt itself (the options "Yes / Yes, and don't ask again / ... / No") is not in the transcript. The command is enough for an attention item; the agents row's `waitingFor: permission prompt` says that it is a permission and not an ordinary running tool. Fixture: `transcript/permission.jsonl`.
- **`claude logs <id>`.** The tail of the session's terminal output as a raw redraw stream (cursor moves and colors, not clean text). For a permission prompt it shows the prompt text. It is only available for sessions that are not removed or stopped. `pending.sh` strips the escape sequences with a perl filter; the runtime has to do the same if it shows this text. Fixtures: `logs/permission.txt`, `logs/question-done.txt`.

What the runtime uses for the text of an attention item: the last assistant text of the transcript, from `QUESTION:` on, for a question. For a permission or a dialog it is `needs` of `state.json`, as that also names the prompt of a subagent, which the main transcript does not have; without that file, the pending `tool_use` of the transcript in the same words (`approve Bash: <command>`), unless that call runs a subagent. While the file is there and has no `needs` yet, only a pending `Bash` call is described, as the words are the same then. When neither says anything the item says only that the worker waits. `claude logs` is not used: it is a redraw stream, and what can be cleaned from it changes from one look to the next, while the text is what tells one prompt from another.

## 4. What a worker may read and write outside its worktree

### The skill

The prompt tells a worker to read and follow `<state dir>/muster/skills/implement-issue-<hash>/SKILL.md`, which muster brings, and the contract that every worker gets (`workfiles.Contract`) is in the appended system prompt, followed by what only Claude Code needs. Seen with Claude Code **2.1.357** and the `haiku` model, for a file outside the worktree and the checkout:

| Started with | `auto` | `manual` | `acceptEdits` | `dontAsk` |
|---|---|---|---|---|
| nothing more | read | permission prompt | permission prompt | denied |
| `--add-dir=<dir>` | refused at the start: `Added folder not trusted` | the same | the same | the same |
| `--allowedTools=Read(/<absolute dir>/**)` | read | read | read | read |

- So muster passes the `Read` rule for the directory of the skill. An absolute path in a rule begins with two slashes. The rule also covers `cat` of a file there (seen in `manual` and `dontAsk`), and paths with spaces, commas and parentheses.
- **The path must have no symbolic link in it.** With a rule and a prompt that name a link to the directory, the read was denied in `dontAsk`. muster resolves the path of its own skill first. For a skill of the user it passes a rule for the path as it is named and one for what its links lead to, separated by a comma: with a linked skill directory either rule alone was denied, and both together let the worker read. Links inside the skill's directory that lead out of it get a rule each, for a dotfiles manager that links single files.
- A path in a rule is a pattern: with a directory `[work]` in it the read was denied until the brackets were escaped with `\`, which muster does for `*`, `?`, `[` and `]`.
- `claude --bg --resume` keeps the rule and the appended system prompt: both are among the options it says it woke the session with, the resumed worker read the files again without a prompt (seen in `manual` and `dontAsk`), and it still knew what the system prompt had said. So answers and fixes need nothing more.
- With `--implement-skill <file>` the rule is for the directory when the file is named `SKILL.md`, and else for the file alone (`Read(/<absolute file>)`), as a prompt file may be next to anything, in the home directory for example. Seen in `dontAsk`: the file was read and the one next to it was denied.
- With `--implement-skill <name>` the prompt is `/<name> <issue url> [rounds]` and the rules are for the directory of the skill: Claude Code reads its `SKILL.md` itself, but without a rule a file next to it was denied in `dontAsk` and `manual`, for a skill of the user and of the checkout. Names are case-sensitive. Seen: a session in a worktree finds a skill of `.claude/skills` that is only in the checkout, not committed, so muster looks in the checkout and in the user's configuration directory. For a name it does not know Claude Code starts a session all the same, whose model says that there is no such command, so muster has to check first.

### Notes


- A background session sets `CLAUDE_JOB_DIR` (`~/.claude/jobs/<id>`; observed: `JOB=/home/user/.claude/jobs/<id>`). A worker can create `$CLAUDE_JOB_DIR/tmp/notes/...` and `$CLAUDE_JOB_DIR/tmp/implement-issue/<n>/...` without a prompt. This is where the contract puts `brief.md`, `plan.md`, `log.md` and `result.md` under worktree isolation.
- **`<git-common-dir>/...`.** In my runs the write **worked** with `--permission-mode auto` (exit 0) and **needed a permission prompt** with `--permission-mode default`. So the skill's statement that a worktree session cannot write there does not hold in every mode. It stays the safe assumption: workers are told to write to the job directory, and the runtime reads `<git-common-dir>/implement-issue/<n>/` only once the job directory is gone (the `lib/notes.sh` order). What is there before is from an earlier worker for the issue; a `result.md` older than the worker is never taken for its result.
- A worktree-isolated session refuses `$(git rev-parse ...)` inside a compound command ("names git in a form too complex to verify that it stays inside the worktree"). The text that muster adds for Claude Code tells the worker so.
- The job directory disappears with `claude rm`. muster copies the notes to `<git-common-dir>/implement-issue/<n>/` before it removes a worker. It first waits (up to 2 minutes) until the session has ended its turn, because a worker may still write after its result. These are refused, and the worker stays: notes in both places of the job directory (copying one would lose the other), symbolic links to something outside the notes (`claude rm` may delete what they point to), a worker whose last message is a question to the user, and a worker of another clone than the one muster runs in.

### Removing a worker

Seen with Claude Code **2.1.348**, on a `done` session with a clean worktree:

- `claude rm <id>` prints `removed <id>` and the worktree's path and exits 0. The row, the worktree with its branch, and the job directory are gone when it returns, also when the row had a `pid`.
- For an id that does not exist it prints `No session matching '<id>'` and exits 1. The runtime looks at `claude agents` and at the job directory first, so a worker that is gone already is not an error.

From the help and the messages of the CLI, not tried:

- It removes the worktree only "if it's safe": with unpushed commits or uncommitted changes it refuses and names a `--discard-unpushed` value that would override it. muster never passes that or `--force-remove-worktree`; it reports the refusal.
- Some messages say that the session was removed and the worktree kept. The runtime therefore checks after `claude rm` that the session is gone from the list (for up to 15 seconds) and that the worktree directory is gone.

## 5. Changes to the phase plan

Nothing breaks: there is a way to message a worker, so the fix loop (#13) and `muster answer` (#12) stay as written. What the later issues must include:

- #7 (startup checks and the worker): check that the directory is trusted and that the permission mode works with `--bg`, with the messages above; give the prompt before `--allowedTools`-style flags; read `state` from the agents row together with the transcript's last `QUESTION:` line.
- #12 and #13 (delivery): use `claude stop <id>` before `--resume`, verify `woke session`, and treat `started a copy` as a failed delivery to clean up. Do not send to a worker that is working or blocked on a permission prompt or dialog.
- #8 (finished workers): `claude stop` leaves the worktree and job directory; only `claude rm` deletes them.

## 6. The triage session

Triage runs `claude -p <prompt> --output-format stream-json --verbose --no-session-persistence --restricted --strict-mcp-config --permission-mode dontAsk --tools=Read,Grep,Glob --disallowedTools=mcp__* --add-dir=<facts> --add-dir=<skill>` in an export of the committed files of origin's default branch as last fetched (`git ls-tree` and `git cat-file`, so without filters and attributes, and without links and files over 1 MiB), which is removed afterwards. Seen with Claude Code **2.1.357** and a subscription login:

- The session had the tools `Glob`, `Grep` and `Read`, and no others. It read files in the current directory and in the added ones. A read elsewhere was refused, as `--restricted` confines the file tools to the working directory and the added ones. It wrote no file.
- It is not in `claude agents`, so it is not taken for a worker.
- Asked for it, the session knew the email address of the logged-in account, the current directory and the operating system, but no memory, `CLAUDE.md` or git status. What the session writes is published, so muster removes email addresses from it.
- An installed skill is not known there: with a skill `probe` in `.claude/skills` of the current directory, `/probe` was answered with "isn't installed in this session", and a command in the skill (``!`...` ``) did not run. So muster looks up the file for `--triage-skill <name>`, in the places of `CheckSkill`, and has the session read it.
- A `Read` rule in `--allowedTools` does not let it read outside the added directories. A link in an added directory to a file outside was refused, and was read once the directory of that file was added as well; an added directory that is a link itself was read. So muster adds the directory of a `SKILL.md` without a `.git` or links that lead out, and else copies the skill, or the one prompt file, to `<run>/triage/skill` for the time of the session.
- The output is a stream of JSON objects, one per line. In the one of type `result`, the last, `result` is the last message, and `is_error` says that the session failed. The runtime looks at `is_error` whatever `subtype` and the exit status are. `--output-format json` gives only that object, without when a limit resets.

From the documentation, not tried:

- `--restricted` ignores the settings of the user and the project, hooks included. `--tools` says nothing about MCP tools, so those are denied by name, too. `--bare` is no alternative, as it does not work with a subscription login.
- `claude -p` counts towards the plan's limits like other sessions. An `ANTHROPIC_API_KEY` in the environment is always used by it; `muster run` asks before it bills metered usage, as for the workers.

The prompt comes first because `--tools` and `--add-dir` take several values.

### Usage limits

A session that fails at a usage limit is told from one that fails otherwise, with the name of the limit and its reset (`pkg/runtime/claude/limit.go`). A real limit cannot be reached on demand.

**Seen** with Claude Code 2.1.357 against a local fake of the API that answered with status 429 and the headers for limits (400 for the credit balance). So the output is real, but what the real server sends is not known from this. The outputs, shortened and with another time zone, are in `testdata/limit`:

- A limit of the plan: `is_error` is true, `subtype` is `success`, `api_error` is `usage_limit_reached`, `api_error_status` is 429, and the exit status is 1.
- Before that comes `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":<unix seconds>,"rateLimitType":"five_hour",...}}`. For the type `overage` the reset is in `overageResetsAt`. Without a reset in the headers there is none in the event and in the message.
- Such events also come with the status `allowed`, in sessions that work, and with `rejected` and no reset when the server limits requests for a moment. So an event alone does not say that a limit was reached.
- The messages `You've hit your 5-hour limit · resets 3:46am (Asia/Tokyo)`, `... · resets 3am (Asia/Tokyo)`, `You've hit your Opus limit · resets ...`, `You've hit your weekly limit · resets Dec 31 at 4:52pm (Asia/Tokyo)`, `... · resets Jan 26, 2027 at 1:46am (Asia/Tokyo)`, `You've hit your limit · resets Jan 6, 2027 at 11:46am (Asia/Tokyo)`, `You've hit your 5-hour limit`, and `You've hit your org's monthly spend limit · ask your admin to raise it at <url> · your 5-hour limit resets 3:46am (Asia/Tokyo)`.
- `Credit balance is too low`, with status 400 and no `api_error`.
- No limit of the user: `API Error: Server is temporarily limiting requests (not your usage limit) · ...`, with status 429 and no `api_error`. The messages of a gateway came after the same words when the answer had no headers for limits, for example `... (not your usage limit) · spend limit reached · resets Dec 31`. They count as ordinary failures, as the session itself says that it is not the usage limit.

**Only documented**, at https://code.claude.com/docs/en/errors, not seen:

- `You've hit your session limit · resets 3:45pm`, `You've hit your weekly limit · resets Mon 12:00am`, `You've hit your Opus limit · resets 3:45pm`, and the same for Sonnet: no time zone, so it is taken for the local one.
- `You've hit your monthly spend limit · raise it at <url>`, `... individual spend limit · ask your admin for a higher limit`, `... org's monthly spend limit · visit <url> to raise it`, `... team's shared budget · ask your admin to raise it at <url>`, `... channel's monthly spend limit · ...`, `... individual usage limit`. They may end in `· your session limit resets 3:45pm`, and there is access again then.
- A gateway's `spend limit reached · resets Dec 1`, where a date alone is 00:00 UTC, `spend limit reached (daily; resets 2026-08-09 00:00 UTC)` and `This request exceeds your group's budget. Ask your organization's admins to raise it, or try again after it resets on November 1 at 00:00 UTC.`, without other words before them.
- `Credit balance too low · Add funds: <url>` and `You're out of usage credits`.
- No limits: `API Error: Request rejected (429) · this may be a temporary capacity issue. ...`, `API Error: Repeated 529 Overloaded errors. ...` and `API Error: Usage credits required for 1M context · ...`.

What the runtime does with it:

- A failed session ended at a limit when `api_error` says so or when its message begins like one of those above. A message that only mentions a limit does not count.
- The reset is the one in the last event when that has the status `rejected`, and else the one in the message. The message goes first for a spend limit that also names the reset of a limit of the plan (the event may have that of the spend limit), and for credits. A reset more than a year ahead is not believed. A time of day is the next one, or one up to 5 minutes ago, also across midnight and when the clocks change, on the weekday if there is one. It is in the time zone that the message names. A time that cannot be read, or one that the clocks leave out, is not known.

## Fixtures

All under `pkg/runtime/claude/testdata/`, from real runs of Claude Code 2.1.337 unless the table says otherwise, redacted: home and repository paths replaced by `/home/user` and `/work/repo`, session ids replaced by `aaaa000N` (short) and `aaaa000N-0000-4000-8000-00000000000N` (UUID), the plan-limit line removed from the logs, the worker prompt of `question-blocked` replaced by a generic one. Timestamps and `pid`s are kept.

| File | State |
|---|---|
| `agents/working.json` | working |
| `agents/permission.json` | blocked on a permission prompt |
| `agents/question-blocked.json` | blocked with no `waitingFor` (a worker that ended its turn on a question) |
| `agents/question-done.json` | done, last message starts with `QUESTION:` |
| `agents/done.json` | done, idle |
| `agents/stopped.json` | stopped |
| `agents/gone.json` | a list that does not contain the target id (look for `aaaa0001`) |
| `state/*.json` | job `state.json` for working, permission, question-blocked, question-done, done |
| `transcript/permission.jsonl` | ends with a `tool_use` that has no result |
| `transcript/question-done.jsonl` | last assistant text starts with `QUESTION:` |
| `limit/*.jsonl` | output of triage sessions that failed at a limit or were refused for a moment, from 2.1.357 and a fake API, see [Usage limits](#usage-limits); fields that are not used are left out |
| `logs/permission.txt`, `logs/question-done.txt` | raw `claude logs` output |

Session ids differ between files of one state only where they came from different runs; `agents/working.json` and `state/working.json` and `agents/done.json` and `state/done.json` are the same session (`aaaa0001`).
