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

## Layout

- `internal/cli`: exit codes, JSON output, confirmation, version
- `internal/ui`: theme, keys, table, dialogs
- `internal/winproc`: reading and safely stopping processes
- `<tool>/main.go` parses flags, `tui.go` draws, the rest is logic with the Windows calls behind an interface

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
