# Rules for coding agents

The lint, the tests and CI enforce most of these rules. Know them before you write code. The configuration is in [.golangci.yml](.golangci.yml), [mise.toml](mise.toml) and [.mockery.yaml](.mockery.yaml); the design is in [docs/design.md](docs/design.md).

## Commands

[mise](https://mise.jdx.dev) installs Go and the tools at pinned versions and runs the tasks. Run a tool through its task, not directly: another version earlier in your `PATH` reports other findings. Set up a clone once:

```sh
mise trust
mise install
```

All of these must pass before you open a pull request; CI runs the same checks:

```sh
mise run lint
mise run test
mise run deadcode      # functions that neither main nor a test reaches
mise run tidy:check    # go.mod and go.sum are up to date
mise run mocks:check   # the generated mocks are up to date
mise run vuln          # calls to known vulnerable symbols
CGO_ENABLED=0 mise exec -- go build ./...
```

These fix what the checks report:

```sh
mise run fmt           # gofmt
mise run fields        # order struct fields for alignment; it drops their comments, so restore them
mise run tidy          # go mod tidy
mise run mocks         # generate the mocks
```

## Architecture

Observe, decide and act are separate. Put new code where its job is:

| Job | Package |
|---|---|
| Decide: state, events, commands, `Reduce`, and the ports (interfaces to the outside world) | `pkg/core` |
| Observe: read through the ports and record what was read as events | `pkg/observe` |
| Run the loop: record events, let core decide, execute the commands through the ports | `pkg/engine` |
| Implement a port: `gh`, Claude Code, Kiro CLI, the event log | an adapter: `pkg/tracker/github`, `pkg/forge/github`, `pkg/runtime/claude`, `pkg/runtime/kiro`, `pkg/store` |
| Share code between adapters | a helper: `pkg/proc`, `pkg/runtime/workfiles` |
| CLI commands, configuration, logging, wiring the adapters | `pkg/cmd` |

- `Reduce` is a pure function: no I/O, no clock, no randomness. The same event log gives the same commands. An adapter reports facts; core decides what they mean.
- `pkg/core` imports only the standard library.
- Of muster's own packages, `pkg/observe` imports only core; `pkg/engine` only core and observe; an adapter only core and the helpers, never another adapter; a helper only core.
- Only `pkg/cmd` imports adapters. `cmd/muster` imports only `pkg/cmd`.
- If you need something that an import rule forbids, define a port in core, implement it in an adapter and wire it in `pkg/cmd`.
- A new package is unguarded until a `depguard` list names it: add it to `.golangci.yml` and to [Import rules](docs/design.md#import-rules) in the same pull request.

## Limits

- A function has at most cognitive and cyclomatic complexity 20, 80 lines and 50 statements. Nested `if` blocks stay below complexity 5 (`nestif`). Test files are exempt from these.
- Lines are at most 140 characters, in test files too.
- When you hit a limit, split the function so that each part has one job. Do not suppress the finding, and do not cut the function at an arbitrary line.

## Errors and contexts

- Wrap an error of another module or the standard library where it enters muster: `fmt.Errorf("read the event log: %w", err)`. An error of muster's own packages, or `ctx.Err()`, may be returned as it is. Test files are exempt.
- Compare errors with `errors.Is` and `errors.As`, never with `==` or a type assertion. Name the values `ErrX` or `errX` and the types `XError` or `xError`.
- Check every returned error and the `ok` of every type assertion. Do not return nil where you found an error.
- Do not return a nil pointer with a nil error: report "not there" with a bool or a sentinel error.
- No package-level mutable state: pass values in. Constants, sentinel errors and `regexp.MustCompile` are fine at package level. Test files are exempt.
- Take a `context.Context` as the first parameter and pass on the one you got. Do not store it in a struct or start a new one with `context.Background()` where you have one.
- Start processes and requests with a context, e.g. `exec.CommandContext`.

## Mocks

- mockery generates the mocks. Never edit one by hand: change the interface or `.mockery.yaml`, then run `mise run mocks`.
- The mocks of the ports are in `pkg/core/mocks`. A mock that only its own package's tests use is a `_mock_test.go` file in that package.
- Only test files import `pkg/core/mocks`, `pkg/core/replaytest` and testify.

## Suppressions

- `//nolint` is the last resort: fix the code first. It needs the linter's name and an explanation, as in `//nolint:gosec // G204: the user's own command, no shell is involved`. One that suppresses nothing fails the lint.
- Never loosen `.golangci.yml`, a test or a CI check to make a change pass.
