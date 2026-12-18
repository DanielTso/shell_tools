# Guide for coding agents

Go terminal tools for PowerShell on Windows 11: `portreaper`, `lockhound`, `pathmedic` and `repohop` are built,
and `updeck` is only designed. Read `docs/ARCHITECTURE.md` for the shared rules and `<tool>/DESIGN.md` for the tool
you are changing. If code and design disagree, say so and do not quietly change either.

## Commands

Run all of these before every commit. `gofmt` must print nothing.

```powershell
gofmt -l .
go vet ./...
go test ./...
go build ./...
```

`repohop`'s tests take about two minutes. Give them a long timeout.

```powershell
go test ./portreaper -run TestName -v       # one test
go vet -tags e2e ./e2e                      # the plain gate does not compile the e2e package
go test -tags e2e -count=1 ./e2e            # screen tests; they build the tools themselves
./scripts/build.ps1 -Version 0.1.0 -Out dist -Package   # release files; -Out must be empty or new
```

The module is `github.com/DanielTso/shell_tools`, Go 1.27, 64-bit Windows only, no cgo. `--version` prints the
value stamped with `-X github.com/DanielTso/shell_tools/internal/cli.stamp=<version>`, else the module version.
CI (`.github/workflows/ci.yml`) runs the gate, `scripts/e2e.ps1` and the e2e tests. Pushing a `v*` tag runs
`release.yml`, which fails unless `CHANGELOG.md` has a `## [<version>]` section.

## Layout

- `internal/cli`: exit codes, JSON output, confirmation, version
- `internal/ui`: theme, keys, table, dialogs
- `internal/winproc`: reading and safely stopping processes. Every tool that stops a process goes through its
  `Terminate`, which also refuses critical processes, service hosts and the tool's own parent chain
- `internal/locks`: Restart Manager lookups of who holds a file. A lookup opens the file, so never pass it an
  online-only OneDrive file
- `internal/nolink`: opening a path part by part without following links. Use it for any file or folder
  whose name comes from a place that is not trusted. `OpenBase` follows links in its own path, so give it
  only a drive, a volume or a path the user typed
- `e2e/` (build tag `e2e`) and `scripts/e2e.ps1`: tests of the built `.exe` files

Each tool has three layers, with dependencies pointing down only:

- `main.go` parses flags and chooses the TUI or `--json`
- `tui.go` is the Bubble Tea model. Slow work runs in a `tea.Cmd`, so `Update` and `View` never block, and refresh
  results carry a sequence number so a late, older result is dropped
- `core.go` and the other logic files are plain Go. They get their data source as a small interface, so tests use
  fakes. The Windows calls, or the runs of git, live in `source_windows.go`

Bubble Tea is v2 (`charm.land/bubbletea/v2`), and v1 examples do not match its API. Check `go doc` before using
one. Keys, confirmations, JSON shape (plain ASCII, camelCase, always an array or an object with one) and exit
codes (`0` ok, `1` failed, `2` bad usage, `3` cancelled) are shared, and listed in `docs/ARCHITECTURE.md`.

## Rules that protect the person running this

People run these tools on computers they need. A mistake can stop the wrong program or break PATH.

- **Never stop a process by PID alone.** Check PID and start time through one handle, as `winproc` does.
- **Never write PATH without a backup**, a check that it has not changed, and a read back. Keep its registry type.
- `HKCU\Environment` can hold secrets in other values. Read and write only `Path`.
- **A repo is not trusted.** Do not run git in one without the checks in `repohop`.
- Stopping and writing always need a confirmation or `--yes`. Only `y` confirms, never `Enter`.
- When something could not be checked, say that. Never report it as "nothing found".

## Tests

- Write the failing test first.
- Stop only processes the test started, and write only in `t.TempDir()`.
- Registry tests use only `HKCU\Software\pathmedic-test-*`. Never write the real PATH on someone's computer.
- Do not run commands that wait for typed input.
- `go test -tags e2e ./e2e` drives the built tools in a pseudo console. The tests that stop programs or write the
  real PATH, and all of `scripts/e2e.ps1`, run only on a GitHub-hosted machine. **Never get round that check.**

## Commits

[Conventional Commits](https://www.conventionalcommits.org/en/v1.0.0/), in the imperative, lowercase, with no
full stop. Add a line to `CHANGELOG.md` under Unreleased for anything a user would notice. Never push or tag
without the owner's approval.
