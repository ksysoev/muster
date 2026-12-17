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
muster status [owner/repo] [--milestone <title or number>]
```

`muster status` shows the state of a run: its repository, its scope, when it started and whether it is still running. Without a repository it uses the origin remote of the current directory. A milestone given by number is looked up through `gh`, so its number and its title show the same run; its title works offline.

## Development

```sh
make test   # unit tests with the race detector
make lint   # golangci-lint
```

## Design

[docs/design.md](docs/design.md) describes the problem, principles, architecture, storage, plugins, API, frontends and the phases.
