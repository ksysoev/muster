# muster

muster orchestrates AI coding agents across GitHub issues and pull requests. It reads a repository's backlog, starts Claude Code workers on the issues, watches them, merges the pull requests that pass and tells you what needs your attention.

It replaces the `work-backlog` skill in [ksysoev/dotfiles](https://github.com/ksysoev/dotfiles/tree/main/skills/work-backlog) with deterministic code. The skill is the behavior muster has to match.

## Status

Phase 1 (a local, foreground orchestrator) is in progress. Nothing is released yet. The direction and the phases are in [docs/design.md](docs/design.md).

## Requirements

- [`gh`](https://cli.github.com/), authenticated for the repository you work on.
- [`claude`](https://docs.claude.com/en/docs/claude-code), the Claude Code CLI.
- The `implement-issue` skill, which each worker runs on its issue.

## Development

```sh
make test   # unit tests with the race detector
make lint   # golangci-lint
```

## Design

[docs/design.md](docs/design.md) describes the problem, principles, architecture, storage, plugins, API, frontends and the phases.
