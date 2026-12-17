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
muster run --no-merge [owner/repo] [--milestone <title or number>] [--rounds <n>] [--permission-mode <mode>] [--yes]
```

`muster run`, started in a local clone of the repository, takes the first ready issue and starts a Claude Code worker on it: a background session named `<repo>-<n>` that runs `/implement-issue` in the worktree `.claude/worktrees/issue-<n>`. It watches the worker, says when the worker needs a permission or asks a question (`claude attach <id>` opens the session; muster answers nothing itself) and ends with the pull request, as `#n → <url>`, or with the reason there is none. The pull request stays open.

When the pull request is open, muster cleans up: it copies the worker's notes (`brief.md`, `plan.md`, `log.md`, `result.md`) to `implement-issue/<n>` in the repository's git directory and then removes the worker, session and worktree, with `claude rm`. Notes of an earlier attempt that are there already are renamed to `<n>.prev-<timestamp>`, never deleted.

- If the notes cannot be kept, muster says `#n: notes not kept (<reason>), worker <id> left in place` and goes on. The same happens when the pull request cannot be checked or when `claude` refuses to remove a worktree, for example because of unpushed commits. The next `muster run` tries again.
- A worker whose pull request is closed or merged by then, and one that stopped, failed or ended without a pull request, stays in place. Remove it with `claude rm <id>` when you no longer need it.

- Before anything starts, muster checks that `claude agents --json` works, `gh` is logged in and the `implement-issue` skill is installed. It warns when the Claude login expires within two days, and asks first when an API key is configured, which the workers would bill instead of your subscription (`--yes` skips the question).
- Ctrl-C stops muster only; the worker keeps going. The same command resumes the run from its event log and watches the worker again.
- One run brings one worker to its end. Run the command again for the next issue. An issue that had a worker is never started again in the same run log, whatever came out of it. A worktree left from an earlier run is reported and not touched, and the next ready issue is taken.

Not there yet: merging pull requests (so `--no-merge` is required), several workers at once (`--parallel` above 1), waiting for new work and notifications. `muster run --help` describes every option; the settings for what is missing are accepted and have no effect.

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
