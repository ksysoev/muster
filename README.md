# muster

muster orchestrates AI coding agents across GitHub issues and pull requests. It reads a repository's backlog, starts Claude Code workers on the issues, watches them, merges the pull requests that pass and tells you what needs your attention.

It replaces the `work-backlog` skill in [ksysoev/dotfiles](https://github.com/ksysoev/dotfiles/tree/main/skills/work-backlog) with deterministic code. The skill is the behavior muster has to match.

## Status

Phase 1 (a local, foreground orchestrator) is in progress. Nothing is released yet. The direction and the phases are in [docs/design.md](docs/design.md).

## Requirements

- [`gh`](https://cli.github.com/), authenticated for the repository you work on.
- [`claude`](https://docs.claude.com/en/docs/claude-code), the Claude Code CLI.
- The `implement-issue` skill, which each worker runs on its issue.

## Usage

```sh
muster plan [owner/repo] [--milestone <title or number>] [--parallel <1-5>]
```

`muster plan` reads the open issues of a repository (one milestone, or all open issues) through `gh` and prints the work queue: how many issues have each status, the ready issues in the order muster would start them and how many would run at once with `--parallel`, the blocked issues with their blockers, the issues waiting for you (`needs-triage`, `needs-review`, never started) and the issues left out and why (`has-pr`, `assigned`, `tracking`, `skipped`). It starts nothing and writes nothing. Without a repository it uses the origin remote of the current directory.

```sh
muster run --no-merge [owner/repo] [--milestone <title or number>] [--parallel <1-5>] [--rounds <n>] [--permission-mode <mode>] [--yes]
```

`muster run`, started in a local clone of the repository, works through the queue: it starts a Claude Code worker on each ready issue, in the order `muster plan` shows, with at most `--parallel` at once (1 by default). A worker is a background session named `<repo>-<n>` that runs `/implement-issue` in the worktree `.claude/worktrees/issue-<n>`. muster watches the workers, says when one needs a permission or asks a question (`claude attach <id>` opens the session; muster answers nothing itself) and prints each one's pull request, as `#n → <url>`, or the reason there is none.

The pull requests stay open for you to merge. A worker whose pull request is open takes up no slot, so the next issue starts. muster looks at the open pull requests every minute. It reads the backlog again every 5 minutes, after each worker's end and after each merge, so an issue starts once all its blockers are closed.

The run goes on while a worker is active, an issue is ready, or a pull request of the run is neither merged nor closed. When only pull requests are left it says which ones it waits for; Ctrl-C ends the wait. The last line says why the run ended: `done` when no issue is left to work on, or `nothing ready` with the issues that are left, for example those blocked by an issue that failed or is not in the queue.

When the pull request is open, muster cleans up: it copies the worker's notes (`brief.md`, `plan.md`, `log.md`, `result.md`) to `implement-issue/<n>` in the repository's git directory and then removes the worker, session and worktree, with `claude rm`. Notes of an earlier attempt that are there already are renamed to `<n>.prev-<timestamp>`, never deleted.

- If the notes cannot be kept, muster says `#n: notes not kept (<reason>), worker <id> left in place` and goes on. The same happens when `claude` refuses to remove a worktree, for example because of unpushed commits. muster tries again when the pull request is merged and at the next `muster run`. When the pull request cannot be checked, the cleanup goes on as soon as it can.
- A worker whose pull request is closed or merged by then, and one that stopped, failed or ended without a pull request, stays in place. Remove it with `claude rm <id>` when you no longer need it.

- Before anything starts, muster checks that `claude agents --json` works, `gh` is logged in and the `implement-issue` skill is installed. It warns when the Claude login expires within two days, and asks first when an API key is configured, which the workers would bill instead of your subscription (`--yes` skips the question).
- Ctrl-C stops muster only; the workers keep going. The same command resumes the run from its event log: it watches the workers that still run, reports those whose session is gone, and checks the open pull requests.
- An issue that had a worker is never started again in the same run log, whatever came out of it. A worktree left from an earlier run is reported and not touched, and the next ready issue is taken.

Not there yet: merging pull requests (so `--no-merge` is required), waiting for new work and notifications. `muster run --help` describes every option; the settings for what is missing are accepted and have no effect.

```sh
muster status [owner/repo] [--milestone <title or number>]
```

`muster status` shows the state of a run: its repository, its scope, when it started and whether it is still running. A run whose process was killed before it could finish is shown as `stopped without finishing`; `muster run` resumes it. Without a repository it uses the origin remote of the current directory. A milestone given by number is looked up through `gh`, so its number and its title show the same run; its title works offline.

## Development

```sh
make test   # unit tests with the race detector
make lint   # golangci-lint
```

## Design

[docs/design.md](docs/design.md) describes the problem, principles, architecture, storage, plugins, API, frontends and the phases.
