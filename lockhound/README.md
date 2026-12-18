# lockhound

See which process is holding a file or folder.

Windows says "Access is denied", `EBUSY` or `EPERM` without saying who is responsible. Type
`lockhound C:\path` and see which process holds it, and how. The list updates by itself when the lock
clears, and you can stop one holder after a confirmation.

**Stopping is a hard stop.** Windows has no dependable way to ask a program in another console to
exit, so the process is ended at once and gets no chance to save its work. Every confirmation says so.
lockhound never asks Windows to close a file handle inside a running program, and never deletes or
unlocks anything.

## Install

Download `lockhound.exe` from the [latest release](https://github.com/DanielTso/shell_tools/releases/latest)
and put it in a folder that is on your PATH. Or, with Go 1.27 or newer:

```powershell
go install github.com/DanielTso/shell_tools/lockhound@latest
```

Needs 64-bit Windows 11. It never asks for administrator rights.
The [main README](../README.md#check-a-download) says how to check a download.

## Commands

| Command | Result |
|---|---|
| `lockhound PATH` | Open the interactive list for a file or folder |
| `lockhound --json PATH` | Print the holders as JSON and exit |
| `lockhound --version`, `--help` | Version, usage |

With no path, or more than one, it prints usage and exits 2. Put a path with spaces in quotes. A path
that does not exist exits 1. Network paths (`\\server\share`, or a mapped network drive) are refused with
exit 2, and are not touched.

### What it finds

- **File open.** A process has the file open. For a folder, every file in it and below is checked.
- **Working folder.** A process is running with its working folder inside the path. It has no file open,
  but it still blocks deleting the folder. PowerShell's `cd` does not change the working folder of its
  process, so a PowerShell window sitting in the folder is correctly not listed.

A path is first turned into its true path (no junctions, no short names), and working folders are
compared by whole path parts, so `C:\dev\foo` never matches `C:\dev\foobar`. lockhound moves its own
working folder to the Windows folder at start and leaves itself out, so it never holds the folder it is
asked about.

### `--json`

Prints one object, with ASCII only so that `ConvertFrom-Json` reads any file name:

```powershell
lockhound --json C:\dev\bakery_ai_shop | ConvertFrom-Json
```

```json
{ "path": "C:\\dev\\x", "holders": [], "checkedFiles": 4112, "verifiedFiles": 4112,
  "onlineOnlyFiles": 0, "unreadableFiles": 0, "unreadableProcesses": 134,
  "stoppedAtLimit": false, "checkError": "" }
```

`holders` is always an array, one entry per process and way of holding. Each has `process`, `pid`,
`how` (`file open` or `working folder`), `where` (relative to the path, `.` for the path itself), `paths`
(every path held this way, absolute), `folder`, `command`, `services`, `system` and `needsAdmin`.
It exits 0 whether or not any holder is found, unless nothing could be checked (below). If the scan itself fails, nothing is printed on
stdout, the reason is on stderr, and it exits 1.

`checkedFiles` is how many files were looked at, and `verifiedFiles` how many of them were really
answered: a file that could not be read is in the first and not in the second. When
`unreadableFiles` is more than 0, "no holders" is the answer for the files that were verified only.

`checkError` is empty when something was checked. It holds the reason when a file could not be checked,
or when not one file of a folder could be (for example access denied). Then "no holders" is not
knowledge, so the object is still printed, the sentence is on stderr, and it exits 1. The interactive
list says the same ("This file could not be checked: ...") instead of "Nothing found".

With more than 5,000 files it prints a note on stderr first, because the first scan can take minutes.

### Exit codes

`0` done, `1` failed, `2` bad usage.

With `--json`, `1` also means that nothing could be checked at all (see `checkError` above): the object is
printed all the same, so a script can read the reason, and must not take "no holders" as an answer.

## Interactive keys

| Key | Action |
|---|---|
| `Up` `Down`, `j` `k` | Move |
| `Enter` | Details of the selected row (process, PID, start time, program, command line, working folder, services, every held path). `Enter` or `Esc` closes them |
| `x` | Ask whether to stop the selected process. Only `y` stops it. `Enter`, `n`, `Esc` and `q` cancel |
| `r` | Scan again. It only adds rows: rechecks already remove what is no longer held. While a scan runs it says `Still scanning.` |
| `?` | Help, with the limits that apply to this scan |
| `Esc` | Close help or details |
| `q`, `Ctrl+C` | Quit. While a stop is running they wait for its result; press `Ctrl+C` a second time to quit anyway. Otherwise they quit at once, even in the middle of a scan or a lookup that has hung |

The header shows `checked 4,112 of 44,975 files`, then `checked 44,975 files` when the scan is done
and every file was answered, and `live`. Only files that were answered count, so it can end as
`checked 1 of 4 files`. When something could not be read, the empty list says `Nothing found in the
files that could be checked.` and not `Nothing found holding this path.` Every 2 seconds the known holders and all working folders are checked again, also during a
scan. `live` becomes `not live` when no recheck has finished for 10 seconds, so a hung Windows call
is visible. The selection follows the process, not the row.

Columns drop as the window narrows: `PID` below 60 columns, then `HOW` below 50.

If you quit during a stop, lockhound says on exit that the stop had not finished, so it may not have
worked, and how to check.

## What cannot be stopped

PIDs 0 and 4, `csrss`, `wininit`, `winlogon`, `services`, `lsass`, `smss`, any process that hosts a
Windows service, other Windows programs and processes in session 0, and lockhound itself and its parent
programs. The row says why when you press `x`. A process that cannot be read without administrator rights
shows `(needs admin)` and cannot be stopped from here; open an administrator terminal and start
lockhound there.

Before stopping, the process is re-checked by PID **and start time** through a single handle, so a
reused PID can never take the place of the process you were shown.

## Limits

- Processes of other users and Windows services may need administrator rights to see. The screen says
  how many were skipped. Nearly always some are.
- A program holding **only the folder handle**, such as a file watcher, is not found. So `Nothing found
  holding this path.` never claims the path is free.
- **Online-only OneDrive files are never checked**, because checking a file opens it, and that could
  download it. The screen says how many were skipped. For a path that is itself online-only, nothing is
  checked.
- A link (symbolic link or junction) in the path is read, not followed by opening it. One that leads to
  the network is refused, and one that leads to an online-only file or folder is treated as online-only.
  A working folder is only listed when its true path is inside the path, so a junction inside the folder
  that leads elsewhere does not count.
- Every path is walked one part at a time, each part opened relative to the folder before it, and every
  folder is listed through the handle that was checked. A folder that is swapped for a link while a scan
  runs is not entered, and a file that has become a link is not asked about: it is counted with the files
  that could not be read, with the reason `a folder in the path became a link`. No handle is kept between
  steps, so `lockhound` never holds the folder it is asked about.
- A path typed in full (`C:\dir\name.` or `\\?\C:\dir\name.`) is taken as written, so a name that ends in a
  dot or a space is its own file. A relative path is joined to the working folder by Windows, which drops a
  dot or a space at the end of a name: type such a name in full.
- The Windows lookup of who holds a file takes names, not handles, and it is given each path with `\\?\` in
  front so that a name ending in a dot or a space is taken as written. After the last check there is still
  a moment, a few milliseconds, before Windows opens the name itself. It cannot be closed without holding
  the folders open, which `lockhound` does not do.
- For a 32-bit program the working folder is read from its own 32-bit block. If that cannot be read, the
  program counts among those that could not be checked, and is never guessed from the 64-bit block.
- A file that is only mapped into memory, with its handle closed, is not found.
- Links and junctions are not followed, which also avoids loops in `node_modules`. It stops at 50,000
  files and says so.
- **The first scan of a folder nobody has opened recently is slow**, about 6 ms per file here: that is
  4 to 5 minutes for 45,000 files, and seconds the next time. Most likely Windows Defender scans each
  file as it is opened for the check. Shallow files are checked first, results show as soon as they are
  found, and the screen shows progress.
- One file the lookup is denied cannot hide a holder in the same batch: a batch with a hit or an error is
  split until single files are named.

## Set the colors

Colors follow the terminal background. Set `SHELLTOOLS_THEME` to `light` or `dark` to override, or
`NO_COLOR` to turn colors off.
