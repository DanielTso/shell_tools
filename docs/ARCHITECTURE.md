# shell_tools: shared architecture

Status: **approved** (2026-12-17). Phases 0 to 2 are built and reviewed; phase 3 (`updeck`) is next.

Five small terminal tools for PowerShell on Windows 11, written in Go. Each replaces a chore
that is currently done by hand with several commands.

| Tool | Job | Design |
|---|---|---|
| `portreaper` | Show what is using a port and stop it | [DESIGN](../portreaper/DESIGN.md) |
| `lockhound` | Show which process is holding a file or folder | [DESIGN](../lockhound/DESIGN.md) |
| `pathmedic` | Find and fix broken PATH entries | [DESIGN](../pathmedic/DESIGN.md) |
| `repohop` | Show the state of every repo and jump to one | [DESIGN](../repohop/DESIGN.md) |
| `updeck` | winget and npm updates in one list | [DESIGN](../updeck/DESIGN.md) |

This file holds everything the tools share. Each tool's DESIGN.md holds its brief, scope and
internals, and does not repeat what is here.

## Goals

- Each tool is one `.exe` that starts fast and does one job.
- All five look and behave the same: same keys, colors, confirmations, flags and exit codes.
- Nothing destructive happens without showing exactly what will happen first.
- Every tool can report what it finds without the TUI, so it can be used in scripts. Making changes
  may be TUI-only where a tool's design says so (`lockhound`, `updeck`, editing in `pathmedic`).

## Non-goals

- Linux or macOS support. The tools depend on Windows APIs.
- Windows PowerShell 5.1 support. The target is PowerShell 7 in Windows Terminal.
- Background services, auto-start, telemetry, self-update.
- Signing binaries, or installers. Releases are plain `.exe` files with checksums.

## Decisions

| # | Decision | Why |
|---|---|---|
| 1 | Go 1.27, 64-bit Windows only | Already installed; single-file output |
| 2 | **One Go module** for all five tools | They share code. Separate modules would need a `go.work` file and version juggling for no benefit |
| 3 | Bubble Tea v2 (`charm.land/bubbletea/v2`) | Current major version. v1 examples online do not match its API |
| 4 | Standard library `flag`, no Cobra | Each tool has only a few flags |
| 5 | Windows calls through `golang.org/x/sys/windows`, no cgo | No C compiler needed |
| 6 | Tools never elevate themselves | If admin rights are needed, the tool says so and stops |
| 7 | One git repo at `C:\dev\shell_tools` | One history, and shared changes land together |

Pinned versions: bubbletea v2.4.1, lipgloss v2.1.1, bubbles v2.2.2, x/sys v0.51.0.

## Approaches considered

1. **Single module, shared internal packages (chosen).** Least setup. The cost is that a change to
   shared code can affect every tool, which the test gate covers.
2. **Five modules plus a shared one.** Independent versions, but every shared change becomes a
   multi-step update. Worth it only if the tools had different owners.
3. **One `shelltools.exe` with subcommands.** Smallest on disk, but loses short command names and
   ties every tool to one release.

## Layout

```
C:\dev\shell_tools\
  go.mod                  module github.com/DanielTso/shell_tools
  docs\ARCHITECTURE.md
  internal\
    ui\                   theme, key bindings, table frame, confirm dialog, status line
    cli\                  JSON output, exit codes, --version
    winproc\              process name, path, command line, folder, parent, safe terminate
    locks\                who is holding a file (Restart Manager)
    nolink\               open a path part by part without following links
  portreaper\             main.go, DESIGN.md, and the tool's own files
  lockhound\
  pathmedic\
  repohop\
  updeck\
```

`go install ./...` builds them all into `%USERPROFILE%\go\bin`.

## Structure inside each tool

Three layers, with dependencies pointing one way only:

```
main.go    parse flags, choose TUI or plain output
  -> tui.go     Bubble Tea model: draws state, turns keys into actions
  -> core.go    the logic: plain Go types and functions, no terminal code
       -> source_windows.go   Windows calls, or running git/winget/npm
```

- `core.go` receives its data source as a small interface, so tests use fake data.
- Slow work always runs in a `tea.Cmd`. `Update` and `View` never block.
- Results from a refresh carry a sequence number, and late results from an older one are dropped.

## Shared behaviour

**Keys**

| Key | Action |
|---|---|
| `Up`/`Down`, `j`/`k` | Move |
| `/` | Filter; `Esc` clears it. Not in `lockhound`, whose lists are short |
| `Space` | Tick, where multi-select applies |
| `Enter` | Main action for the row, or its details. If the action changes something, this only opens the confirmation |
| `r` | Refresh |
| `?` | Help |
| `q`, `Ctrl+C` | Quit |

**Confirmations** name the exact target, default to No, and need `y`. `Enter` never confirms.

**Flags:** `--json` prints JSON to stdout and never opens the TUI. `--version` and `--help` work
everywhere. Command-line commands that change something accept `--yes`. Without `--yes` and without an
interactive terminal, they refuse and exit 2.

**JSON** is always an array, or an object with a top-level array, so `| ConvertFrom-Json` gives
objects. Field names are camelCase and treated as stable. It is plain ASCII, because PowerShell does not
read program output as UTF-8 by default.

**Exit codes:** `0` success, `1` failure, `2` bad usage, `3` cancelled or nothing chosen.

**Errors** go to stderr and say what failed and what to do next. A field that cannot be read
because of permissions shows as `(needs admin)`, never blank.

**Display:** colors follow the terminal's light or dark background and `NO_COLOR`. Setting
`SHELLTOOLS_THEME` to `light` or `dark` overrides detection, which not every terminal supports. State is never shown by color
alone. Below 60 columns, less important columns drop out before text is cut.

## Shared packages

**`winproc`**
- Identifies a process by PID **and start time**. PIDs get reused, so `Terminate` rechecks the
  start time and refuses on a mismatch.
- Refuses to terminate PIDs 0 and 4, a fixed list of critical processes (`csrss`, `wininit`,
  `winlogon`, `services`, `lsass`, `smss`), any process hosting a Windows service, and the tool's own
  parent chain. Every tool that stops processes goes through this one function.
- Details are read after the process list is taken, so a PID can change hands in between. The time is
  recorded just **before** the list is taken, and any process that started later is treated as gone.
  Without this, a new program could appear under an old one's name, or as somebody else's child.
- Looks up which services a PID hosts with `EnumServicesStatusEx`, which works without admin.
- Reports the process's session. Session 0 is where Windows runs services.
- Reads a process's working folder from its memory. Tested on this machine without admin: readable
  for 182 of 322 processes. The rest belong to Windows or other accounts.

**`locks`**
- Wraps the Windows Restart Manager: file paths in, list of holding processes out.
- Tested here: correctly names the holder of a locked file and of `claude.exe`. It returns
  "access denied" for folders, so folder handling belongs to `lockhound`.
- One folder, denied file or path of 260 characters makes the whole call fail without results.
- A lookup opens the file. Never pass in an online-only OneDrive file, because that could download it.
- Paths are passed with `\\?\` in front, so names are taken as written.

**`nolink`**
- Opens a path one part at a time, each part relative to the handle of the one before, and never
  follows a symbolic link or a junction. Reads and lists through the handle it checked.
- Names are taken as written: `report.txt.` is not `report.txt`. A short 8.3 name finds the entry, which
  is then opened and reported by its long name. A folder that answers for another name gives
  `ErrNameMismatch`, which is not "not found".
- `OpenBase` follows links in its own path, so give it only a drive, a volume or a path the user typed.
- Tested here: it needs no admin, and it can look at a file that another program holds alone.

**Windows calls used by one tool only** live in that tool's `source_windows.go`, not in a shared
package. Calls that `x/sys` does not wrap are loaded lazily from the system DLL.

**Walking folders.** Skip symlinks and junctions by checking the reparse tag. Do not skip everything
that has a reparse point or that Go reports as `ModeIrregular`, because OneDrive files can look like
that too.
Open what you checked through the same handle: a name that is checked and then opened again by its
path can be a different thing the second time.

## Testing

- **Core:** table-driven tests with fake data sources. This is where most tests live.
- **TUI:** send messages to `Update` and check the state and `View().Content`. No screenshots.
- **Windows calls:** a few live tests against things the test creates itself, such as its own
  listener, locked file or temp folder. Tests never touch real PATH, processes or packages.

**Verification gate,** which must pass before every commit:

```powershell
gofmt -l .          # must print nothing
go vet ./...
go test ./...
go build ./...
```

Each tool also needs a hands-on check in Windows Terminal, because automated tests cannot judge
how a TUI feels.

## Build plan

| Phase | Work | Runs |
|---|---|---|
| 0 | `git init`, module, pinned dependencies | Alone |
| 1 | `ui`, `cli`, `winproc`, then `portreaper` | Alone, one builder |
| - | **You try `portreaper`** and settle look and keys | Stop point |
| 2 | `lockhound` (with `locks`), `pathmedic`, `repohop` | Three builders in parallel |
| 3 | `updeck`, which uses `locks` | Alone |

Why not five at once: the first tool settles the shared code. Built at the same time, five builders
would each invent their own version of it, and the merge would cost more than the parallel work saves.

In phase 2 each builder works in its own git worktree and edits only its own folder (`lockhound`
also owns `internal\locks`). `go.mod` and the other shared packages are frozen. A builder that needs
a shared change reports it instead of making it.

**Models**

| Role | Model |
|---|---|
| Design, and any design change during the build | Fable 5.2, high effort |
| Orchestration: hand out work, run the gate, merge | Opus 5.5 |
| Building | Sonnet 5.5, one per tool |
| Review of code that kills processes or writes PATH | Opus 5.5, separate from the builder |

The main session's model is set in `.claude/settings.json`, and the agent files in `.claude/agents/` set the
others, so nobody switches models by hand.

## Risks

| Risk | Handling |
|---|---|
| Builders write Bubble Tea v1 code from memory | Phase 1 code is the reference; check `go doc` before using an API |
| Antivirus flags an unsigned tool that ends processes | Built locally; if it happens, decide then on an exclusion |
| Shared code changes break a finished tool | The gate builds and tests all tools every time |

## Done means

A tool is done when its DESIGN.md acceptance list passes, the gate is clean, it has been tried by
hand in Windows Terminal, and its folder has a short README with install and usage.
