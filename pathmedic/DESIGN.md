# pathmedic: design

Status: **approved, built** (2026-12-17). Some hands-on checks are still open. Shared rules are in [ARCHITECTURE](../docs/ARCHITECTURE.md).

## Brief

**Problem.** PATH collects dead entries as programs update and move. The Windows editor shows a list
but not which entries are broken.

This machine today: 18 machine entries, all fine. 19 user entries, of which 6 point to folders that
do not exist and 1 is empty, so 7 issues. `go\bin` exists since `portreaper` was installed. Five of the six
contain a version number, but only ffmpeg has a newer folder, and that one is already on line 18. PyCharm,
WebStorm, IntelliJ, rclone and Ollama are not in the Windows list of installed programs. So here the fix is
to remove entries.

**Solution.** Show every entry with its health, suggest a fix, preview the change, back up, then save.

**Success.** The broken entries are fixed or removed in one sitting, nothing that worked stops
working, and any change can be undone with one command.

## Scope

**In v1**
- Show machine and user PATH with a status for each entry
- Detect missing folders, empty entries, and duplicates within or across the two lists
- Suggest a replacement when a similar folder with another version exists next to the missing one
- Remove, replace and reorder entries in the **user** PATH
- Preview, automatic backup, and restore

**Not in v1**
- Editing the machine PATH. It is shown read-only, because it needs admin and is healthy here
- Other environment variables
- Finding commands hidden by an earlier PATH entry

## Screen

```
 pathmedic                              user 19 (7 issues)   machine 18 (ok)
 #   STATUS     ENTRY
>5   missing    C:\Program Files\JetBrains\PyCharm 2025.2.4\bin
 12  empty      (blank entry)
 13  missing    C:\Users\alice\AppData\Local\…\ffmpeg-8.1.2-full_build\bin
                newer: ffmpeg-9.1-full_build, already on user line 18
 19  ok         %USERPROFILE%\go\bin

 Enter details  d remove  f use suggestion  J/K reorder  s save  u undo  Tab machine  ? help  q quit
```

Nothing is written until `s`, which shows every line to be added, removed or moved.

## Commands

| Command | Result |
|---|---|
| `pathmedic` | Open the TUI |
| `pathmedic --json` | Print all entries and their status |
| `pathmedic backups` | List backups |
| `pathmedic restore <id> [--yes]` | Put a backup back, after a preview |

There is no "fix everything" command in v1. Every change is chosen by hand.

## Architecture

```
registry (raw text + type) -> split -> expand copy for checks -> status + suggestion
edits -> new raw text -> preview -> backup -> conflict check -> write -> notify Windows
```

- `source_windows.go`: reads and writes `HKCU\Environment` `Path` through `x/sys/windows/registry`,
  and reads the machine value. Read the type along with the text, and write back with the matching
  call (`SetExpandStringValue` for `REG_EXPAND_SZ`).
- `core.go`: pure functions to parse, classify, suggest, edit and compare.

**Rules that protect the PATH**
1. **Keep the raw text.** Entries such as `%USERPROFILE%\...` are expanded only for checking.
   Untouched entries are written back exactly as they were.
2. **Keep the registry type,** `REG_EXPAND_SZ`. Writing a plain string would break `%VAR%` entries.
3. **Never use `setx`.** It cuts values at 1,024 characters, and this user PATH is 1,118.
4. **Back up first** to `%LOCALAPPDATA%\pathmedic\backups`. If the backup fails, do not write.
5. **Check for conflicts.** If PATH changed since it was read, stop and reload.
6. **Read back after writing,** and report a failure if it does not match.
7. **Notify Windows** with `WM_SETTINGCHANGE`, so newly started programs get the change. Use
   `SendMessageTimeoutW` from `user32.dll`, because a plain send can hang on a frozen window.
   Shells that are already open keep the old PATH, and the tool says so.

**Entries that are missing for a good reason.** A short built-in list, starting with
`%USERPROFILE%\go\bin`, is shown as `kept` and not counted as an issue. An entry on a drive that is
not connected is `unavailable`, not `missing`. So is any entry that cannot be checked, such as a server that
does not answer within 2 seconds.

**Suggestions.** For every folder name in the path that contains a version, look beside it for names that
match once version numbers are removed, and where the rest of the path also exists. Offer the highest
version, or say which line already has it. Never apply it automatically. Looking only in the closest folder
that still exists is not enough: an old folder can be left behind without its `bin`, like PyCharm's here.

## Risks

| Risk | Handling |
|---|---|
| Damaged PATH | Rules 1 to 6, plus a separate review of the write code |
| A wrong suggestion | Always shown in full and chosen by hand |
| Tests changing the real PATH | Tests write to a temporary registry key, never `Environment` |

## Acceptance

- [x] Reading and saving with no edits leaves the value byte-for-byte identical
- [x] `%VAR%` entries and the registry type survive an edit to another entry
- [x] A 4,000-character PATH saves without being cut
- [x] Entries differing only by case, trailing `\` or `%VAR%` form count as duplicates
- [x] A change made elsewhere between read and save is detected, and nothing is written
- [x] Restore returns the exact earlier value
- [x] `go\bin` is not reported as a problem before it exists
- [ ] A terminal opened from the Start menu sees the change without signing out (hands-on check B; no test can prove it)
