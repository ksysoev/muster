# muster

muster orchestrates AI coding agents across GitHub issues and pull requests. It reads a repository's backlog, starts Claude Code or Kiro CLI workers on the issues, watches them, merges the pull requests that pass and tells you what needs your attention.

It replaces the `work-backlog` skill in [ksysoev/dotfiles](https://github.com/ksysoev/dotfiles/tree/main/skills/work-backlog) with deterministic code. The skill is the behavior muster has to match.

## Status

Phase 1 (a local, foreground orchestrator) is in progress. Nothing is released yet. The direction and the phases are in [docs/design.md](docs/design.md).

## Requirements

- [`gh`](https://cli.github.com/), authenticated for the repository you work on, version 2.48 or newer (`gh api --slurp`).
- [`claude`](https://docs.claude.com/en/docs/claude-code), the Claude Code CLI, or, for `--agent kiro`, [`kiro-cli`](https://kiro.dev/docs/cli/), the Kiro CLI, logged in.

No skill has to be installed: muster brings the one that its workers follow (see [The skill of the workers](#the-skill-of-the-workers)), and you can [choose another](#choosing-another-skill).

## Usage

```sh
muster plan [owner/repo] [--milestone <title or number>] [--parallel <1-5>]
```

`muster plan` reads the open issues of a repository (one milestone, or all open issues) through `gh` and prints the work queue: how many issues have each status, the ready issues in the order muster would start them and how many would run at once with `--parallel`, the blocked issues with their blockers, the issues waiting for you (`needs-triage`, `needs-review`, never started) and the issues left out and why (`has-pr`, `assigned`, `tracking`, `skipped`). It starts nothing and writes nothing. Without a repository it uses the origin remote of the current directory.

```sh
muster run [owner/repo] [--milestone <title or number>] [--parallel <1-5>] [--rounds <n>] [--no-merge] [--idle-exit <min>] [--permission-mode <mode>] [--agent <claude|kiro>] [--kiro-trust-tools <list>] [--implement-skill <name, path or built-in>] [--triage-skill <name, path or built-in>] [--no-triage] [--yes]
```

`muster run`, started in a local clone of the repository, works through the queue: it starts a Claude Code worker on each ready issue, in the order `muster plan` shows, with at most `--parallel` at once (1 by default). A worker is a background session named `<repo>-<n>` that follows [muster's own skill](#the-skill-of-the-workers) in the worktree `.claude/worktrees/issue-<n>` (a `WorktreeCreate` hook that moves worktrees is not supported, and `muster run` refuses to start with one, see below). muster watches the workers, tells you what [needs you](#what-needs-you) and prints each one's pull request, as `#n → <url>`, or the reason there is none.

A worker whose pull request is open takes up no slot, so the next issue starts. muster looks at the open pull requests every minute and merges each one that passes, one at a time:

- It passes when its checks passed (the required ones, or all of them when none is required), no reviewer's latest review requests changes, it has no conflicts and GitHub does not block it. When no check is required, it waits until 2 minutes after its last change, as more checks may come; one without any checks waits up to 15 minutes for them when its base branch has some.
- muster merges it at exactly the commit that passed, squashed, else with a merge commit, else rebased, as the repository and the rules of the base branch allow, and deletes the branch on GitHub unless other open pull requests are based on it or come from it. It says `#n merged → unblocks #a, #b`, or `unblocks nothing`.
- In a repository with a merge queue the request is made once. GitHub does the rest, and muster tells you when the pull request is merged or was dropped from the queue.
- A merge that fails is reported and tried again every 10 minutes while the pull request passes.
- One that waits for checks or a review, is a draft or cannot be read is looked at again a minute later. One that failed its checks, has conflicts, is behind its base branch or has changes requested is reported and left to you. It is merged once it passes.

With `--no-merge` muster merges nothing, and the pull requests stay open for you to merge. A pull request that a worker did not report is always yours. So is one that a worker reported and that cannot be its own, because someone else opened it, it closes other issues than the worker's or it is older than the worker: muster says so once, does not wait for it and leaves the worker in place.

muster reads the backlog again every 5 minutes, after each worker's end and after each merge, so an issue starts once all its blockers are closed. A blocker that was closed as a duplicate does not count as done: the issue goes on waiting for the original, also when that is in another repository, and `muster plan` shows it as blocked by that. muster only derives this; GitHub itself shows the issue as unblocked.

A follow-up starts later than that. It is an issue labelled `follow-up` whose body names the issue it came from, its source, for example with `<!-- follow-up-of: #27 -->` or "Found while working on #27". While the source has an active worker or an open pull request in the same run, a ready follow-up waits, whether triage or you accepted it, as it would otherwise start from a default branch without the change it builds on:

- The run says once `#31 waits for #27, its source`, and the status table counts it as held and not as ready. It takes no slot: other ready issues start before it.
- It starts in the same run once the pull request is merged. It also starts when the pull request is closed without being merged, and when the worker ended without one.
- With `--no-merge`, and when muster gave up on the pull request, it waits until you merge or close it. muster goes on looking at such a pull request every minute.
- A follow-up whose source has neither a worker nor an open pull request in the run starts like any other issue. So does one whose body only mentions an issue and does not say that it came from it.

`muster plan` knows no run, so it shows such a follow-up as ready.

The run goes on while a worker is active, an issue is ready, a follow-up waits for its source, or a pull request of the run is neither merged nor closed. After a merge it also waits up to 5 minutes for GitHub to close the issue. When only pull requests are left it says which ones it waits for; Ctrl-C ends the wait. The last line says why the run ended: `done` when no issue is left to work on, or `nothing ready` with the issues that are left, for example those blocked by an issue that failed or is not in the queue.

After each read of the backlog muster prints what changed in it since the one before:

- `new #n <status>`: an issue appeared, or came back. A `ready` one starts when a slot is free, a follow-up not before its source is done.
- `changed #n <status>`: its status is another one, for example because you removed `needs-review` or a blocker was closed.
- `gone #n`: it was closed or left the milestone before a worker started it.
- `gone #n <session>`: the same while a worker is on it. The worker keeps running.

Otherwise issues that had a worker, or whose worker could not be started, are not mentioned. A resumed run prints what changed while muster was not running.

With `--idle-exit <min>` the run does not end when nothing is left to do: it prints `queue empty, watching for new issues (<min> min left)` and goes on reading the backlog for that many minutes (up to 720). An issue that starts ends the wait, and the full time counts again once that work is done; so does a pull request that the run has to wait for. An issue that waits for you (`needs-review`, or `needs-triage` when muster does not [triage](#triage) it) does not. When the time runs out, muster reads the backlog once more and the last line says `no new work for <min> min`. The same command continues the same wait after Ctrl-C or a crash; with another `--idle-exit` a new one begins.

When the pull request is merged, or open with `--no-merge`, muster cleans up: it copies the worker's notes (`brief.md`, `plan.md`, `log.md`, `result.md`) to `implement-issue/<n>` in the repository's git directory and then removes the worker, session and worktree, with `claude rm`. Notes of an earlier attempt that are there already are renamed to `<n>.prev-<timestamp>`, never deleted.

- If the notes cannot be kept, muster says `#n: notes not kept (<reason>), worker <id> left in place` and goes on. The same happens when `claude` refuses to remove a worktree, for example because of unpushed commits. muster tries again at the next `muster run` and, with `--no-merge`, when the pull request is merged. When the pull request cannot be checked, the cleanup goes on as soon as it can.
- A worker whose pull request is closed, or with `--no-merge` also merged, by then, and one that stopped, failed or ended without a pull request, stays in place. Remove it with `claude rm <id>` when you no longer need it.

- Before anything starts, muster checks that `claude agents --json` works, `gh` is logged in and no `WorktreeCreate` hook is defined (see below). It warns when the Claude login expires within two days, and asks first when metered billing is configured (an API key or key helper, `ANTHROPIC_AUTH_TOKEN`, the Bedrock or Vertex switches, in the environment or the settings' `env`, or a login that `claude auth status` shows as `api_key`, `api_key_helper` or `third_party`), which the workers would bill instead of your subscription (`--yes` skips the question).
- muster needs each worktree at `.claude/worktrees/<name>`, and a `WorktreeCreate` hook can put it elsewhere, which muster does not support. `muster run` reads the user's, the project's (`.claude/settings.json`), the local (`.claude/settings.local.json`) and the managed Claude Code settings files, and when any defines a `WorktreeCreate` hook it refuses to start, names the files and records no event. There is no flag to run anyway. A file that cannot be read or parsed is logged and skipped. Hooks defined by plugins are not checked.
- `--agent` names the program that runs the workers, also set by `MUSTER_AGENT` or the `agent` key of the config file (flag first, then the environment, then the file; `claude` by default). It is `claude`, Claude Code, or `kiro`, Kiro CLI (see [Kiro workers](#kiro-workers)); any other name is refused before anything starts. The run's event log records the agent: a resumed run keeps the one it was started with and refuses another one, naming both, and a run from before this was recorded is a `claude` run. `muster answer` and `muster status` take the agent from the log.
- Ctrl-C stops muster only; the workers keep going. The same command resumes the run from its event log: it watches the workers that still run, reports those whose session is gone, and checks the open pull requests.
- A run belongs to the checkout it was started in, the main checkout of the clone (a linked worktree of it counts too). `muster run` and `muster answer` in another clone of the repository refuse, name that checkout and write nothing; run them from there. `muster status` works from anywhere and shows the checkout. When the checkout is gone, or is no longer a clone of the repository, `muster run` takes the run over and says that it moved. A run from before this was recorded belongs to the first checkout that resumes it.
- An issue that had a worker is never started again in the same run log, whatever came out of it. A worktree left from an earlier run is reported and not touched, and the next ready issue is taken.

Not there yet: sending a pull request that does not pass back to its worker, and progress updates. `muster run --help` describes every option; the settings for what is missing are accepted and have no effect.

```sh
muster skills list
muster skills export <name> <dir>
```

`muster skills list` prints the name and a one-line description of each skill that muster brings. `muster skills export` copies one, with its helper files, to `<dir>/<name>/`, as the start of your own, and prints the path of its `SKILL.md`: `muster skills export implement-issue ./skills` writes the files that `muster run` of the same binary gives its workers to `./skills/implement-issue/`. Missing directories are made. When `<dir>/<name>` exists already, the command fails and changes nothing, and a name that muster does not know is refused with the valid ones. Neither command needs network access, a repository or an agent.

An exported skill has the front matter (`name` and `description`) that Claude Code and Kiro CLI need to offer it as an installed skill: export it to `~/.claude/skills` or `~/.kiro/skills` to have it offered in your own sessions. The skill leaves some rules to the program that starts the session, and `muster run` tells them to its workers: where the notes go, what `log.md` and `result.md` look like and how to ask you something. Nobody tells them to a session that you start yourself, so write them into the copy first. The workers of `muster run` follow the built-in one all the same, unless you [choose the copy](#choosing-another-skill).

### Triage

Issues labelled `needs-triage` are not started. That is what workers put on the follow-ups they file, so `muster run` judges these issues itself, and what it accepts is started in the same run:

- One session judges the issues that wait at that moment, up to 20, whoever wrote them, as long as they are in the scope of the run. It runs beside the workers and takes up none of the `--parallel` slots, and there is only one at a time.
- **Accepted**: muster comments the reason on the issue and removes `needs-triage`. The issue is started like any other, once its blockers are closed and a slot is free, and a follow-up once its source has no worker and no open pull request in the run any more. That holds only for issues [of the project](#issues-of-people-outside-the-project); any other goes to you.
- **Needs review**: a person has to decide. muster comments the question and the reason, adds `needs-review` (and creates the label if the repository has none), removes `needs-triage` and shows you the question. Answer it on the issue and remove `needs-review` to have it started.
- **Duplicate** of another open issue: muster adds what only the duplicate says, if anything, as a comment to the other issue (marked as unchecked, as anyone may have written the duplicate; no worker starts on the other issue before), unless its author is [outside the project](#issues-of-people-outside-the-project) (see there), comments the reason on the duplicate, closes it on GitHub as a duplicate and removes `needs-triage`. The run prints `#34 duplicate of #12, closed`. Right before that muster checks that the other issue is open. When it is not, or when the session names an issue that does not exist, is in another repository, or is itself a duplicate or left to you by the same session, nothing is closed: the issue is one that needs review, and the question says why. The same goes for a duplicate that adds something while the other issue is already being worked on, by a worker of the run or in a pull request that is open, whoever opened that, or that the run saw merged a moment ago: the worker reads the comments only when it starts, and the merge closes the issue. Nothing is written to the other issue then, and the question names it, its pull request and what the duplicate adds. If the work does not cover that, remove `needs-review` to have the duplicate started. One that adds nothing is closed all the same. In a run with `--milestone`, a duplicate of an issue that is in another milestone or in none is not closed either, as the run starts no work on that one, which would leave the milestone unnoticed: nothing is written to the other issue, and the question names it, its milestone and the reason for the verdict. Close the duplicate yourself, or remove `needs-review` to have it started. A duplicate of an issue that waits for a person itself is not closed either, whoever wrote either issue and whatever the duplicate adds: the other issue has `needs-review` right before the close (muster reads its labels then), or an earlier session of the run left it to you and that is not on GitHub yet. Nothing is written to the other issue, and the question names it, says that it waits for a decision itself and has the reason for the verdict and what the duplicate adds. When several of these apply, you get one question: an issue outside the milestone comes first, then one that waits for you, then one that is already being worked on. If the author of a duplicate that adds something is outside the project, that question says so and has what the duplicate adds, too. Of two issues of one session that cover the same concern, the clearer one is accepted first and the other is closed. An issue that a worker is on or that has an open pull request is never closed. When a close was wrong, reopen the issue: it is started like any other, or judged again if you add `needs-triage`.
- muster looks at the issue again right before it changes it, and leaves it alone when it was closed, left the scope of the run, was assigned to someone else, got an open pull request or lost `needs-triage` meanwhile. It writes nothing else to GitHub: no other labels, no milestones.
- An issue with a verdict is judged again only when it gets the label `needs-triage` again, at most 3 times in a run. When the label does not go away, for example because a bot sets it, the issue is left to you.
- When a session fails, takes longer than 20 minutes or gives no usable verdict for an issue, a second one judges it. After that the issue keeps its label and is shown to you. A session that stops at a [usage limit](#usage-limits-of-the-triage) does not count. While GitHub's rate limit is hit or the issues cannot be read, muster waits and tries again. When GitHub refuses to change an issue, muster tries 3 times, about a minute apart, and then leaves it to you; the next `muster run` goes on where it stopped.
- The run does not end while issues are being judged or wait for it. It prints one line per verdict; the status table, `muster status` and the final report show them as well.

The session is one of the agent of the run, with your login, so it counts towards your plan's limits or credits like a worker: a `claude -p`, or a `kiro-cli chat` for [`--agent kiro`](#kiro-workers). It can read the files that are committed on the default branch of `origin`, as last fetched, and those that muster writes for it to the run's state directory (the issues with their comments, where follow-ups came from, the milestone, and the open and recently closed issues), and nothing else: it does not see your checkout with what is ignored or not committed there, and it has no shell, no network tools, no MCP servers and no tool that writes. It ignores your settings and hooks, so a login or an API key that is configured only in a settings file of Claude Code is not available to it. Anyone who can open an issue writes something that the session reads, and what it answers is posted under your account. muster removes email addresses from it, as the session may know that of your account, and nobody is notified by an `@name` in it. The session follows a skill that muster brings, [pkg/skills/triage-issues](pkg/skills/triage-issues/SKILL.md), or [your own](#choosing-the-triage-skill).

To turn it off, use `--no-triage`, `MUSTER_NO_TRIAGE=true` or `no_triage: true` in the config file: no session is started, nothing is written to the issues, and you are told of every `needs-triage` issue.

#### Usage limits of the triage

A Claude Code session that fails because a usage limit of your account is reached is no failed try. What happens next depends on when the limit resets:

- **Within 6 hours**, as a session limit mostly does: muster waits and starts the session again after the reset, at the earliest 5 minutes after it stopped. It says so once, `triage of #31 stopped at a usage limit (session limit), waiting until 15:45:00 to try again`, and the status table and `muster status` show it. Meanwhile the run stays open, workers and pull requests are watched, ready issues start, and new `needs-triage` issues join the next session. A run that you stop and resume before the reset goes on waiting. At another limit after the reset, the same rules apply again.
- **Later, or at a time that is not known**, such as a weekly limit, a spend limit or used-up credits: muster names the limit, `triage of #31 stopped at a usage limit (weekly limit, resets Mon 21 Dec 00:00), left to you`, and leaves the issues to you at once. It starts no other session before the reset, also not for issues that come later. The next `muster run` tries again.

A spend limit whose message says when your session limit resets follows that time, as you have access again then. The message that the server limits requests for a moment is not about your limit and counts as a failed try. A gateway's spend limit that Claude Code reports in such a message counts as one, too. This does not cover the workers, nor triage with Kiro CLI.

#### Issues of people outside the project

A worker does what an issue says, with your credentials, so triage never starts one on an issue of someone outside the project without you. The session judges such an issue like any other, but when it would accept it, muster makes that a review: it comments that the author is not part of the project and what the session found, replaces `needs-triage` with `needs-review` and shows you both. Remove `needs-review` to have the issue started.

- The author belongs to the project when GitHub reports them as owner, member or collaborator of the repository, or when it is the account that muster runs with, as for the follow-ups that workers file. Everyone else is outside: also past contributors, bots, members of the organization whose membership GitHub does not show, and authors whose account was deleted.
- muster applies the rule itself, whatever the agent, the triage skill or the issue says. There is no setting for it.
- An issue that the session calls a duplicate of one that the same session accepted, but that waits for you by this rule, is not closed but waits for you, too.
- An issue of someone outside that the session calls a duplicate and that adds nothing is closed as usual. One that adds something is not closed, and nothing is written to the other issue, so that its worker does not read text of a stranger as a comment of yours, and does not wait either. The duplicate gets `needs-review` instead, and the question names the other issue and the author, says that the author is not part of the project, and has the reason for the verdict and what the duplicate adds. If it is worth it, bring that over to the other issue yourself and close the duplicate; muster does not do it after your answer. Removing `needs-review` has the duplicate started, as for every review. Only the author of the duplicate counts: what a stranger comments on an issue of the project may still end up in what a duplicate adds.
- A run of an older version that is resumed keeps the verdicts it has already recorded.
- **Only `needs-triage` holds an issue back: one without the label is started whoever wrote it.** In a public repository, have the label set on new issues, for example by an issue template. An issue that is opened without the template does not get it.

#### Choosing the triage skill

To triage by a policy of your own, give another skill with `--triage-skill`, `MUSTER_TRIAGE_SKILL` or the `triage_skill` key of the config file:

```sh
muster run --triage-skill my-triage              # a skill installed for the agent
muster run --triage-skill ./prompts/triage.md    # a skill or prompt file
```

The value means the same, `built-in` for muster's own skill included, is refused with the same messages and is kept by a resumed run in the same way as [that of `--implement-skill`](#choosing-another-skill). With `--no-triage` the setting is not checked: no skill is looked for, and a value that is not valid is ignored. `muster run` prints `triage_skill` with its configuration, and `muster status` shows it for a run that triages.

- The session reads the file, also that of an installed skill, and follows it. It has only tools that read and search files, so what an agent does with an installed skill beyond reading it, such as running the commands in it or its hooks, does not happen.
- It can read everything in the directory of an installed skill or of a file named `SKILL.md`, so give that a directory of its own, without secrets. A skill whose directory or links have the checkout or a linked worktree in them, such as a `SKILL.md` at the root of the checkout, is refused. Of any other file the session gets a copy of that file alone. A skill that is or contains a clone, or has links that lead out of its directory, is copied, too, without its `.git` and with what the links lead to. A Kiro session reads nothing outside its own directory, so it always gets a copy, except of a skill on the default branch of `origin`, which is among the files of the repository there.
- A skill directory can have at most 1000 files and directories, and a file that is copied at most 1 MiB. `muster run` refuses more before anything starts; only larger files next to a `SKILL.md` are left out, with a warning.
- Whatever the skill says, muster tells the session which issues to judge, where the facts are, that it can only read, and what each verdict means. The session must end with one JSON object, and this wins over the skill:

```json
{"verdicts": [
  {"issue": 31, "verdict": "accept", "reason": "..."},
  {"issue": 32, "verdict": "review", "question": "...", "reason": "..."},
  {"issue": 33, "verdict": "duplicate", "duplicate_of": 12, "reason": "...", "detail": "..."}
]}
```

Every issue gets exactly one verdict. The `reason` is always needed, the `question` for a `review` and `duplicate_of` for a `duplicate`; the `detail`, what the duplicate adds to the original, may be left out. A skill can decide which issues get which verdict and how the texts read. It cannot add a kind of verdict or an action: an unknown verdict counts as none, and muster does what is listed [above](#triage) and nothing else. A skill can be as short as this:

```markdown
Accept bugs that say how to reproduce them. Leave every new feature to a person, and ask whether it fits the roadmap.
```

To start from the built-in skill, export it with `muster skills export triage-issues ./skills` and give `./skills/triage-issues/SKILL.md`.

### The skill of the workers

A worker takes its issue from a fresh branch to a green pull request: it reads the issue, plans, implements, reviews its own change, tries it by hand, files what it found outside the scope as issues labelled `follow-up` and `needs-triage`, opens the pull request and waits for CI. How it does that is a skill that muster brings, [pkg/skills/implement-issue](pkg/skills/implement-issue/SKILL.md): plain Markdown that works with every agent.

`muster run` writes the skill to `muster/skills/implement-issue-<hash>` in the state directory (`$XDG_STATE_HOME`, or `~/.local/state`) and tells each worker to read the file there. Nothing is copied into the repository or into a skill directory of an agent, and an installed skill for the same job, such as `implement-issue`, is not used unless you [ask for it](#choosing-another-skill). The hash is that of the content, so another version of muster writes another directory and a worker that is running keeps the files it started with. The directories are small and muster does not delete them; remove those that no worker uses when you like. When the files cannot be written, the run fails before anything starts and names the directory.

The files are outside the worktree of the worker. Claude Code workers get a permission to read that directory, and nothing else, so they do so without a prompt in every permission mode.

muster approves no command for a worker. With `--permission-mode manual` or `acceptEdits` a worker asks before commands that your Claude Code settings do not allow, and with `dontAsk` they are denied. For those modes, allow in your settings what the skill needs, besides the project's own checks: the `git` commands it runs (such as `Bash(git fetch origin *)`, `Bash(git add *)`, `Bash(git commit *)`, `Bash(git push -u origin *)`), `Bash(gh issue view *)`, `Bash(gh issue create *)`, `Bash(gh label *)`, `Bash(gh pr create *)`, `Bash(gh pr checks *)` and `Bash(gh run *)`. Waiting for CI runs under a time limit, so it needs a rule with that limit written out, such as `Bash(timeout -k 10s 30m gh pr checks *)`. A `*` before the command, as in `Bash(timeout *)`, allows every command, and so does `Bash(git *)`. An installed `implement-issue` skill may have allowed some of them with `allowed-tools`; that applies only when you choose that skill.

#### Choosing another skill

`--implement-skill`, `MUSTER_IMPLEMENT_SKILL` or the `implement_skill` key of the config file (in that order) replaces the built-in skill:

```sh
muster run --implement-skill my-skill                  # a skill installed for the agent
muster run --implement-skill ./prompts/implement.md    # a skill or prompt file
muster run --implement-skill built-in                  # the skill that muster brings
```

- **A name** is a skill that is installed for the agent. The worker gets it as `/my-skill <issue url> [rounds]`. Claude Code workers find it in `skills/<name>/SKILL.md` of `~/.claude` (or `$CLAUDE_CONFIG_DIR`) or of `.claude` in the checkout, Kiro workers in `~/.kiro/skills` or `~/.agents/skills`, or in `.kiro/skills` or `.agents/skills` of the default branch of `origin` as last fetched, from which their worktrees are made. Symbolic links that are committed there are followed, such as `.kiro/skills` to `../.claude/skills`, but not out of the repository. A name has letters, digits, `.`, `_` and `-`; skills of plugins (`plugin:skill`) are not supported.
- **A path** is a value that contains a path separator or ends in `.md`. A relative path is taken from the current directory, also one of the config file or the environment, so give an absolute one there. The worker is told to read and follow the file, as with the built-in skill. A Claude Code worker may read everything in the directory of an installed skill or of a file named `SKILL.md` without asking, but of any other file only that file, so put a skill of several files in a directory of its own with a `SKILL.md`. The worker reads the file itself, not a copy: leave it in place while workers run.
- **`built-in`** is the skill that muster brings, as when nothing is set. It is for a resumed run that was started with another skill, and for a run that is not to use the one that the config file or the environment names. It is never looked up as an installed skill: give one of that name by its path.

Before anything starts, `muster run` refuses an empty value, a name that the agent does not find, with the places it searched and, for Kiro, a committed link that leads nowhere or out of the repository, and a path that is missing, cannot be read or is not a regular file.

The run's event log records the setting, a path as an absolute one, so a resumed run keeps it. One given on resume is used for the next workers, and the run prints one line, such as `implement_skill changes from (built-in) to my-skill.` To go back to the built-in skill, resume with `--implement-skill built-in`; later resumes without the setting stay with it. A run that moves to another checkout takes the same file there. `muster run` prints the setting with its configuration and `muster status` shows it.

Your skill needs to know nothing about muster. Whatever it says, muster tells every worker its contract, which wins over the skill:

- to keep `brief.md`, `plan.md` and `log.md` in the directory that muster names, with the headings in `log.md` that `muster status` shows as progress;
- to write `result.md` there as the very last step, with a first line such as `status: pr-open <pr-url> ci=green`, `status: stopped <reason>` or `status: failed <reason>`, and the follow-up issues on the second;
- to ask with a final message that starts with `QUESTION:`.

To change only some of what the built-in skill does, export it, edit the copy and choose that:

```sh
muster skills export implement-issue ./skills
muster run --implement-skill ./skills/implement-issue/SKILL.md
```

But a file as short as this one works too:

```markdown
Read the issue and its comments, then implement it on a new branch from the default branch of origin.
Add tests and run the project's checks until they pass. Push the branch, open a pull request that closes the
issue and wait for its checks.
```

### Kiro workers

With `--agent kiro` each worker is a `kiro-cli chat --no-interactive --agent-engine=v3 --output-format stream-json` that follows [muster's own skill](#the-skill-of-the-workers), or the one you chose, for its issue in its own worktree, `.muster/worktrees/issue-<n>`, made detached from the default branch of `origin` (`origin/HEAD`, fetched first; `git remote set-head origin --auto` sets it). muster adds `.muster/` to the repository's `info/exclude`. kiro-cli runs detached, so Ctrl-C of muster leaves it running, and its stream, its standard error and its notes go to a job directory, `muster/kiro/issue-<n>` in the git directory. The worker's id is its Kiro session id. [docs/runtime-kiro.md](docs/runtime-kiro.md) says what muster reads.

- Workers run on the v3 engine of Kiro CLI, also when `chat.agentEngine` in your Kiro settings names another one: muster is built on what v3 reports. When `kiro-cli` cannot run v3, muster says so and starts no worker: update it with `kiro-cli update`. A worker that an older muster started on another engine stays on that one.
- Before anything starts, muster checks that `kiro-cli` is installed and knows the v3 engine, that `kiro-cli whoami` shows a login, and that the default branch of origin, from which the worktrees are made, is known: without it, `git remote set-head origin --auto`. No billing question is asked: the workers use the credits of your Kiro plan.
- A worker trusts every tool (`--trust-all-tools`), or only those of `--kiro-trust-tools` (`kiro_trust_tools`: a list in the config file, or a value separated by commas, also in `MUSTER_KIRO_TRUST_TOOLS`; empty, also an empty variable or a null key, trusts none). The value `all`, alone, trusts every tool, as when the setting is not given; in a list `all` is a tool's name like the others, and a tool named `all` is listed on its own with a comma, as `all,`. In non-interactive mode a tool that is not trusted is denied and the worker goes on without it. A list needs `fs_read` (or `read`): without it the worker cannot read the skill file it is to follow, which is outside its worktree, and `muster run` warns.
- On v3 some names in a list trust more or less than you may expect, and muster does not warn about it. `kiro-cli chat --help` says that `fs_write` also trusts deleting files, that `fs_read` does not trust the `code` tool, and that a trusted tool may be used on any path, outside the worktree too. A list does not keep the MCP servers of the repository (`.kiro/settings/mcp.json`) from being started: a worker starts them without asking, and the list limits only the use of their tools.
- The run's event log records the setting, so a resumed run keeps it: a run started with `--kiro-trust-tools fs_read` and resumed without the setting starts its next workers with `fs_read` only, not with every tool. A value given on resume (flag, environment or config file) replaces the recorded one from then on, and the run prints one line with the old and the new value, such as `kiro_trust_tools changes from fs_read to fs_read,fs_write.` To go back to every tool on a resume, give `all` (`--kiro-trust-tools all`): the run prints `kiro_trust_tools changes from fs_read to (all).` Leaving the setting out does not do that, it keeps the recorded tools, and an empty value trusts none (`... to (none).`). A config file that sets `kiro_trust_tools` gives it on every resume. A run from before this was recorded trusts every tool. `muster run` prints the setting with the rest of its configuration (`kiro_trust_tools: (all)`, `(none)` or the list), and `muster status` shows it for a Kiro run.
- **Warning:** by default, when muster passes `--trust-all-tools` to kiro-cli, a worker runs every shell command and writes every file it decides to, without asking anyone. It works in its worktree, but nothing keeps it there: it runs as you, with your files, your `gh` login and your network. Start Kiro workers only on repositories and issues you trust, or narrow the tools with `--kiro-trust-tools`.
- A worker runs one turn. One whose turn ended with a question is reported as asking it, and `muster answer` sends the answer by resuming the session for another turn (`kiro-cli chat --resume-id <id> --no-interactive ...` in its worktree); fixes of pull requests that do not pass are sent the same way. A worker resumed by `muster run` trusts the tools of that run's settings (those given now, else those the log records), as a new worker does; one resumed by `muster answer`, which does not know them, trusts those it was started with, as its job records. The answer is an argument of `kiro-cli`, so the process list shows it while the turn runs, as it shows the first prompt. You can also open the session yourself with `cd .muster/worktrees/issue-<n> && kiro-cli chat --resume-id <id>`, as muster says. While that session runs, muster counts the worker as working: it sends it nothing, and neither keeps its notes nor removes it.
- A job directory left without its worktree is reported like a worktree left from an earlier run: that issue is not started, the run goes on.
- [Triage](#triage) works as with Claude Code, with the same skill and the same verdicts. Its session, a `kiro-cli chat` too, does not use `--kiro-trust-tools`: it has only Kiro's tools that read and search files, and may use them only in a directory that muster makes for it in the run's state directory, with the committed files of the repository, the facts from GitHub and the skill. It runs without your Kiro settings, custom agents, skills, MCP servers and saved permissions (muster gives it a `KIRO_HOME` of its own, which is removed afterwards), so it uses Kiro's default model and is not in your list of sessions. It uses credits of your Kiro plan.
- The cleanup keeps the notes as for Claude Code workers, then removes the worktree with `git worktree remove` (never forced), its local branch and the job directory. Uncommitted changes or commits that are on no remote stop it, and muster reports them; the commits that the worker's merged pull request holds do not, also when its branch is gone from the remote and pruned. To give a worker up yourself: `git worktree remove .muster/worktrees/issue-<n> && rm -r .git/muster/kiro/issue-<n>`.

```sh
muster status [owner/repo] [--milestone <title or number>]
```

`muster status` shows the state of a run: its repository, its scope, when it started and whether it is still running, the skill of its workers (`implement_skill`) and, if it triages, of its triage (`triage_skill`), and for a run with Kiro workers the tools they may use (`kiro_trust_tools`). A run whose process was killed before it could finish is shown as `stopped without finishing`; `muster run` resumes it. Without a repository it uses the origin remote of the current directory. A milestone given by number is looked up through `gh`, so its number and its title show the same run; its title works offline. When no run has the names given, `muster status` asks `gh` for the IDs of the repository and the milestone and finds a run that was started before either was renamed or transferred, in its old directory, and says so; `muster run` and `muster answer` do the same. When `gh` cannot be asked, `muster status` adds that a renamed run could not be checked. A run that muster started before it recorded these IDs is not found after a rename.

Below that, `muster status` lists what needs you now, with its age and what to do:

```
attention: 2
  1h05m  #20 needs triage: Old follow-up — triage it, with /review-issues or by hand, and remove the label needs-triage; it is not started before
  12m  #7 asks: Keep the old flag? — muster answer 7 --repo owner/repo "<your answer>", or claude attach 1a2b3c4d
```

```sh
muster answer <issue> [text] [--milestone <title or number>] [--repo owner/repo] [--yes]
```

`muster answer` sends your answer to the worker that asked a question. Without a text it reads standard input. While `muster run` is going it hands the answer to that process; otherwise it sends the answer itself, from a local clone of the repository. A question is answered once. When nothing could be sent, muster says why, and you can run the command again. An answer that may not have arrived is recorded, and muster prints the text to paste after `claude attach <id>`. Until you paste it the worker keeps its place in the run; `claude rm <id>` gives the worker up instead. When this command sends the answer itself and the worker would bill metered usage, it asks first, like `muster run`; an answer read from standard input needs `--yes` then. Permission prompts and dialogs are refused: muster never answers those.

## What needs you

`muster run` prints one line when something needs you, and `muster status` lists it until it is settled:

- a worker waits for a permission, asks a question or waits in a dialog;
- a worker still waits 10 minutes after your answer reached it;
- a worker is idle with no result: at once when an open pull request closes its issue, otherwise after 20 minutes;
- an issue has the label `needs-review`, or `needs-triage` and muster does not [triage](#triage) it, got no verdict or stopped at a [usage limit](#usage-limits-of-the-triage) that does not reset soon. It is not started until you remove the label. When triage left the issue to you, its question is shown. An issue that got the label after its worker was started is listed too;
- `claude agents` has failed for 5 minutes, so muster cannot see the workers.

To be told elsewhere, set `notify_command` in the config file (or `MUSTER_NOTIFY_COMMAND`):

```yaml
notify_command: /usr/local/bin/notify-me --title muster
```

It is a program and its arguments, separated by spaces, and gets the message as one more argument, once for everything that needs you. No shell is involved, so quotes and variables mean nothing: put anything longer in a script. A command that fails or takes longer than 10 seconds is logged and changes nothing in the run. When the run ends, muster sends what is left first, but gives up after a command that hangs, and 10 seconds after Ctrl-C.

## Development

[mise](https://mise.jdx.dev) installs Go and the development tools at the versions pinned in [mise.toml](mise.toml), and runs the tasks. CI uses the same ones.

```sh
mise trust             # once per clone: allow its mise.toml
mise install           # Go, golangci-lint, mockery, fieldalignment, deadcode and govulncheck

mise run test          # unit tests with the race detector
mise run lint          # golangci-lint
mise run deadcode      # fail on functions that neither main nor a test reaches
mise run vuln          # fail if the code calls a known vulnerable symbol
mise run mocks         # generate the mocks with mockery
mise run tidy          # go mod tidy
mise run mocks:check   # fail if the mocks are not up to date
mise run tidy:check    # fail if go.mod or go.sum is not up to date
mise run fmt           # gofmt
mise run fields        # fix the field alignment
```

To bump a tool, change its version in `mise.toml` and run `mise lock`, which updates the checksums in `mise.lock`.

[AGENTS.md](AGENTS.md) has the rules that the lint, the tests and CI enforce, for coding agents and people alike.

## Design

[docs/design.md](docs/design.md) describes the problem, principles, architecture, storage, plugins, API, frontends and the phases.
