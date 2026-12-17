# portreaper

See what is listening on a TCP port, which project it belongs to, and stop it.

A dev server says "port 3000 is already in use". Type `portreaper 3000`, see which project folder
holds the port (several `node.exe` rows look identical without it), and stop it with two keypresses.

**Stopping is a hard stop.** Windows has no dependable way to ask a program in another console to
exit, so the process is ended at once and gets no chance to save its work. Every confirmation says so.

## Install

Download `portreaper.exe` from the [latest release](https://github.com/DanielTso/shell_tools/releases/latest)
and put it in a folder that is on your PATH. Or, with Go 1.27 or newer:

```powershell
go install github.com/DanielTso/shell_tools/portreaper@latest
```

Needs 64-bit Windows 11. It never asks for administrator rights.
The [main README](../README.md#check-a-download) says how to check a download.

## Commands

| Command | Result |
|---|---|
| `portreaper` | Open the interactive list |
| `portreaper 3000` | Open it, showing only port 3000 |
| `portreaper --json [port]` | Print listeners as JSON and exit |
| `portreaper kill 3000 [--tree] [--yes]` | Stop the process holding the port |
| `portreaper --version`, `--help` | Version, usage |

Flags may come before or after the port: `portreaper kill 3000 --yes` works.

### `kill`

- `--tree` also stops the process's children, children first. If any child cannot be stopped (for
  example it hosts a Windows service), nothing is stopped and that child is named.
- Without `--yes` it shows each process (name, PID, folder), says it is a hard stop, and asks `[y/N]`.
  Only `y` stops anything.
- Without `--yes` and without a terminal (a script) it refuses and exits 2. Nothing is stopped.
- If nothing listens on the port, or more than one process does, it says so and stops nothing. Use the
  interactive list to choose.
- After stopping, it waits up to 3 seconds and reports whether the port is free. If a watcher such as
  `nodemon` took the port again, it names the new process and its parent, and exits 1.

### `--json`

Always an array, sorted by port then PID, including Windows system rows (see the `system` field).
No match prints `[]` and exits 0.

```powershell
portreaper --json 3000 | ConvertFrom-Json
```

Fields: `port`, `pid`, `process`, `folder`, `command`, `addresses`, `services`, `system`, `needsAdmin`.
When `needsAdmin` is true the folder could not be read (the process belongs to an elevated terminal
or another account) and `folder` is empty.

### Exit codes

`0` success, `1` failure, `2` bad usage, `3` cancelled.

## Interactive keys

| Key | Action |
|---|---|
| `Up` `Down`, `j` `k` | Move |
| `Enter` | Open the stop confirmation for the selected row (never stops by itself) |
| `t` | Same, for the process and its children |
| `y` | In a confirmation: stop. `Enter`, `n`, `Esc`, `q` cancel |
| `a` | Show or hide Windows system processes |
| `/` | Filter by port, process, folder or command; `Enter` keeps it, `Esc` clears it |
| `r` | Refresh now (it also refreshes every 2 seconds) |
| `?` | Help |
| `q`, `Ctrl+C` | Quit. While a stop is running they wait for its result; press `Ctrl+C` a second time to quit anyway |

The selection follows the process, not the row, so it stays put while the list changes.

A folder shown as `(needs admin)` means the process is running as administrator or another account.
It stays visible, but stopping it needs an administrator terminal.

## What cannot be stopped

PIDs 0 and 4, `csrss`, `wininit`, `winlogon`, `services`, `lsass`, `smss`, any process that hosts a
Windows service, and portreaper itself and its parent programs. The row shows why.

Before stopping, the process is re-checked by PID **and start time** through a single handle, so a
reused PID can never take the place of the process you were shown.

## Set the colors

Colors follow the terminal background. Set `SHELLTOOLS_THEME` to `light` or `dark` to override, or
`NO_COLOR` to turn colors off.
