# portreaper: design

Status: **approved, built** (2026-12-17). Shared rules are in [ARCHITECTURE](../docs/ARCHITECTURE.md).

## Brief

**Problem.** A dev server says "port 3000 is already in use". Finding the cause means looking up the
port, matching a PID to a process, then working out which of several `node.exe` processes it is.

**Solution.** Type `portreaper 3000`, see which project is holding the port, press a key to stop it.

**Success.** From "port in use" to a free port in one command and two keypresses, without ever
stopping the wrong `node.exe`.

## Scope

**In v1**
- List TCP listeners, IPv4 and IPv6, with one row per process and port
- Show port, process, PID, project folder and command line
- Hide Windows' own listeners by default; `a` shows all
- Stop one process, or the process and its children
- Plain output: `--json` and `kill`

**Not in v1**
- UDP, outgoing connections, remote machines
- Stopping Windows services. The service is named, and the row cannot be stopped
- Restarting what was stopped

## Screen

```
 portreaper                                        3 listeners  (16 system hidden)
 PORT   PID     PROCESS    FOLDER                     COMMAND
>3000   21840   node       C:\dev\bakery_ai_shop      next dev
 5173   9312    node       C:\dev\shell_tools         vite
 42050  18048   OneDrive   -                          OneDrive.Sync.Service.exe

 Enter stop   t stop with children   a show all   / filter   r refresh   q quit
```

The folder column matters most: several `node` rows look identical without it.

## Commands

| Command | Result |
|---|---|
| `portreaper` | Open the TUI |
| `portreaper 3000` | Open the TUI filtered to exactly port 3000 |
| `portreaper --json [port]` | Print listeners as JSON |
| `portreaper kill 3000 [--tree] [--yes]` | Stop the holder; asks first unless `--yes` |

## Architecture

```
iphlpapi GetExtendedTcpTable (v4, v6) -> merge by PID and port -> winproc details -> rows
```

- `source_windows.go`: calls `GetExtendedTcpTable` through a lazy-loaded `iphlpapi.dll`, because
  `x/sys` does not wrap it. Retries when the table grows between the size call and the read.
- `core.go`: merges v4 and v6 rows, classifies system and user processes, filters, builds the child
  tree from a process snapshot.
- `tui.go`: refreshes every 2 seconds and keeps the selection on the same process, not the same row.

**System rows** are hidden until `a` is pressed. A row is a system row if its process hosts a service,
runs from the Windows folder, is on the critical list, or is in session 0.

Being unreadable does not make a row a system row. A dev server started from an admin terminal cannot
be read, but it is in the user's session, so it stays visible with `(needs admin)` for its folder.
Trying to stop it explains that an admin terminal is needed.

**Stopping a process**
1. Confirm, showing name, PID, port and folder, plus each child when stopping the tree.
2. `winproc.Terminate` rechecks PID and start time, then ends it. Children go first.
3. Wait up to 3 seconds for the port to be free, then report the real result.
4. If the port is taken again by a new process, name it and its parent. This is what happens when a
   watcher like `nodemon` restarts the server.

5. If another process was already listening on the same port, say it is still listening. Do not report
   it as having taken the port again, and do not wait for it.
6. If only some targets were stopped, name the ones that were, then the error.
7. Quitting waits until a stop in progress has finished and its result is shown. A second Ctrl+C during
   the same stop quits anyway, so a hung Windows call cannot trap the user. The program then says on
   stderr that the stop had not finished, to check with `portreaper PORT`, and exits with 1. Any other
   way out during a stop (such as Ctrl+Break) is reported the same way. If the result was already known,
   it is printed instead, and the exit code is 0 only if the port was freed.

The time is recorded before the port list is read, and a process that started after it is left out of
that refresh, for the same reason as in `winproc`.

There is no gentle stop. Windows has no dependable way to send Ctrl+C to a program in another
console, so this is a hard stop, and the confirmation says so.

## Risks

| Risk | Handling |
|---|---|
| Wrong process stopped after PID reuse | Start time check in `winproc` |
| Unsaved work lost | Confirmation states it is a hard stop |
| Folder not readable | Show `(needs admin)`, and `-` only when the process has no useful folder |

## Acceptance

- [x] A test listener on a random port appears with the right PID and folder
- [x] The same port on IPv4 and IPv6 shows as one row
- [x] `portreaper 300` does not match port 3000
- [x] Stopping a test server frees the port, and the tool reports it
- [x] A changed start time makes it refuse to stop the process
- [x] System processes and processes hosting a service cannot be stopped
- [x] An unreadable process in the user's session is visible by default and shows `(needs admin)`
- [x] `Enter` opens the confirmation, and a second `Enter` does not stop anything
- [x] `kill` without `--yes` in a non-interactive shell exits 2 and stops nothing
- [x] `portreaper --json | ConvertFrom-Json` gives objects with `port`, `pid`, `process`, `folder`
