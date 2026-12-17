# pathmedic

Find the broken entries in your PATH, and fix the user PATH by hand with a preview, a backup and an undo.

The Windows editor shows the list but not which entries are dead. `pathmedic` shows every entry of the
machine and user PATH with its health: missing folders, blank entries, duplicates, and entries that cannot
be checked. For a missing folder that has a sibling with another version (`ffmpeg-8.1.2` and `ffmpeg-9.1`) it
suggests the replacement and says if that folder is already listed.

**It changes only the user PATH, and only when you press `s` and then `y`.** The machine PATH is shown
read-only. Nothing is written without a backup, and every change can be undone with one command.

## Install

Download `pathmedic.exe` from the [latest release](https://github.com/DanielTso/shell_tools/releases/latest)
and put it in a folder that is on your PATH. Or, with Go 1.27 or newer:

```powershell
go install github.com/DanielTso/shell_tools/pathmedic@latest
```

Needs 64-bit Windows 11. It never asks for administrator rights.
The [main README](../README.md#check-a-download) says how to check a download.

## Commands

| Command | Result |
|---|---|
| `pathmedic` | Open the interactive list |
| `pathmedic --json` | Print every entry and its status as JSON and exit |
| `pathmedic backups [--json]` | List the backups, newest first |
| `pathmedic restore ID [--yes]` | Put a backup back, after showing what changes |
| `pathmedic --version`, `--help` | Version, usage |

There is no "fix everything" command: every change is chosen by hand in the list.

### `--json`

Always an array, machine entries first (the order Windows searches them), then user entries. Text is
printed exactly as stored, so `%USERPROFILE%\go\bin` stays that way.

```powershell
pathmedic --json | ConvertFrom-Json | Where-Object status -eq missing
```

Fields: `scope` (`user` or `machine`), `line`, `entry`, `folder` (what was checked after expanding `%VAR%`),
`status`, `note`, `suggestion`, `suggestionAt` (such as `user line 18`, when the suggested folder is already
listed), `duplicateOf`. The exit code is 0 even when there are issues.

### `backups` and `restore`

`pathmedic backups` prints id, date, entries, characters and reason. A file that cannot be read is listed
as damaged and cannot be restored.

`pathmedic restore 20261217-143205` shows what would change, line by line, and asks `[y/N]`. Only `y`
restores. Before it writes, it makes a backup of the PATH it is about to replace, so a restore can be undone
too. If PATH changes while the question is open, nothing is written.

- Without a terminal (a script) it needs `--yes`, or it exits 2 before reading anything.
- If the PATH already matches the backup, it says so and writes nothing.
- If the user PATH holds something that is not text, it refuses.

### Exit codes

`0` success, `1` failure, `2` bad usage, `3` cancelled.

## Interactive keys

| Key | Action |
|---|---|
| `Up` `Down`, `j` `k` | Move |
| `Enter` | Details of the entry, wrapped and never cut. `Enter`, `Esc` or `q` closes them |
| `Tab` | Switch between the user and the machine list. The machine list is read-only |
| `d` | Remove the selected entry (on screen only) |
| `f` | Use the suggestion in place of the entry. If the suggested folder is already listed, it says where and changes nothing |
| `J` `K` | Move the entry down or up (not while a filter is on) |
| `u` | Take back the last edit, again and again. Saving or reloading clears this |
| `s` | Review every change, then `y` saves. `Enter`, `n` and `Esc` do not. Scroll with `Up` `Down` and read to the end first |
| `/` | Filter by entry, status or note (`/missing`); `Enter` keeps it, `Esc` clears it |
| `r` | Reload from the registry and check again (asks first if there are unsaved changes) |
| `?` | Help |
| `q`, `Ctrl+C` | Quit (asks first if there are unsaved changes). While a save is running they wait; press `Ctrl+C` a second time to quit anyway |

Edits change only the list on screen. The header shows `3 unsaved` while the text differs from what was
loaded, and moving an entry away and back is not a change.

## What each status means

| Status | Meaning | Counted as an issue |
|---|---|---|
| `ok` | The folder exists | no |
| `missing` | The folder does not exist, the name is a file, or `%NAME%` is not set | yes |
| `empty` | A blank entry (harmless, but untidy) | yes |
| `duplicate` | The same folder as an earlier entry. Windows reads the machine PATH first, so the later copy is flagged and the first never is | yes |
| `kept` | Missing for a good reason: made later by a tool (`%USERPROFILE%\go\bin`, `%APPDATA%\npm`, `%USERPROFILE%\.dotnet\tools`) | no |
| `unavailable` | Could not be checked: a drive that is not connected, a server that does not answer in 2 seconds, `(needs admin)`, or an entry that depends on the current folder | no |
| `checking` | The check has not finished yet | no |

Entries with quotes, or with spaces before or after, get a note: some programs do not understand them.

## How a save works

1. `s` shows every line to be removed, replaced, moved or added, with full text. Nothing is written yet.
2. `y` makes a backup first. If that fails, nothing is written.
3. PATH is compared with what you were looking at. If another program changed it, nothing is written and
   the screen reloads (and tells you how many edits were dropped).
4. It is written with the registry type it already had (`REG_EXPAND_SZ` keeps `%VAR%` entries working), then
   read back and compared. Entries you did not touch are written back exactly as they were.
5. Windows is told (`WM_SETTINGCHANGE`), so programs started afterwards get the new PATH.

**Terminals that are already open keep the old PATH.** Open a new one. If a terminal opened afterwards still
has the old PATH, sign out and in.

When the screen closes after a save, the message with the undo command is printed.

If PATH was written but could not be read back to check it, the screen says so and gives the undo command,
marks the list as out of date, and asks you to press `r`. Windows is told about the change in that case too,
because PATH was written.

## Backups

Backups are plain JSON files in `%LOCALAPPDATA%\pathmedic\backups`, one for each save or restore, named by
date and time (`20261217-143205.json`). Each holds the whole old value, its type and the reason.

They are never deleted automatically; each is a few KB. To delete old ones:

```powershell
Remove-Item $env:LOCALAPPDATA\pathmedic\backups\20261217-*.json
```

To undo a save: `pathmedic restore <id>`.

### If pathmedic cannot start

These put the PATH back by hand. Copy the **whole block**, with its first and last line: then a wrong file name
stops it before anything is written. A single `Set-ItemProperty` line with a wrong file name would empty the PATH.

From a text copy that you made yourself:

```powershell
& {
    $t = Get-Content -Raw C:\tmp\path-before.txt -ErrorAction Stop
    if ([string]::IsNullOrWhiteSpace($t)) { throw 'The copy is empty. Nothing was written.' }
    Set-ItemProperty HKCU:\Environment Path $t -Type ExpandString
}
```

From a backup file. Put in the right id:

```powershell
& {
    $b = Get-Content -Raw "$env:LOCALAPPDATA\pathmedic\backups\20261217-143205.json" -ErrorAction Stop |
        ConvertFrom-Json -ErrorAction Stop
    if ($b.version -ne 1 -or [string]::IsNullOrWhiteSpace($b.text)) { throw 'Not a usable backup. Nothing was written.' }
    Set-ItemProperty HKCU:\Environment Path $b.text -Type ($b.type -eq 'REG_SZ' ? 'String' : 'ExpandString')
}
```

This does not tell Windows about the change, so sign out and in afterwards.

## Limits

- Only the user PATH can be edited. The machine PATH needs administrator rights and is shown read-only.
- A value that is not text, has text after a NUL character, or is not valid UTF-16 is shown but never edited.
- Short 8.3 names and junctions are not followed when looking for duplicates.
- Windows cannot compare and write in one step. If another program writes in the roughly 0.1 millisecond
  between the check and the write, its change is overwritten, and it is not in the backup.
- Restoring a value that was stored without its final NUL character, or with extra ones, writes the same text
  and type with exactly one.

## Set the colors

Colors follow the terminal background. Set `SHELLTOOLS_THEME` to `light` or `dark` to override, or
`NO_COLOR` to turn colors off.
