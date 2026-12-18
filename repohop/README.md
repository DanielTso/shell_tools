# repohop

See every git repo, what state it is in, and jump to one.

Projects spread over many folders are easy to forget, and easy to leave with uncommitted or unpushed
work. Type `rh`, see every repo with its branch, changes, sync state and last commit, pick one, and the
terminal moves there.

`repohop` never changes your files. It only reads, and it fetches when you ask (`f` or `F`).

## Install

Download `repohop.exe` from the [latest release](https://github.com/DanielTso/shell_tools/releases/latest)
and put it in a folder that is on your PATH. Or, with Go 1.27 or newer:

```powershell
go install github.com/DanielTso/shell_tools/repohop@latest
```

Needs 64-bit Windows 11, PowerShell 7 and git on PATH. It never asks for administrator rights.
The [main README](../README.md#check-a-download) says how to check a download.

## Set up `rh`

A program cannot change the folder of the shell that started it, so `rh` is a small PowerShell function.
Add this one line to your PowerShell profile, whose path is in `$PROFILE`:

```powershell
Invoke-Expression (& repohop init pwsh | Out-String)
```

The profile does not have to exist yet: `New-Item -Force $PROFILE` makes it. `repohop` prints the
function but never edits the profile itself.

If `rh` clashes with something else, choose another name:
`Invoke-Expression (& repohop init pwsh --name hop | Out-String)`. The function warns when an alias of the
same name would hide it.

## Commands

| Command | Result |
|---|---|
| `rh` | Open the list, then move to the repo you choose |
| `rh bake` | Move straight there if one repo matches, otherwise open the list filtered |
| `repohop --json` | Print every repo and its state as JSON |
| `repohop init pwsh [--name NAME]` | Print the PowerShell function |
| `repohop --version`, `--help` | Version, usage |

`rh WORDS` matches repos whose name holds every word, ignoring case. A repo named exactly like the words
wins, so `rh web` works beside `web-old`. When two repos share a name, they are shown as `app (x)` and
`app (y)`, with their parent folder, and either label picks one. Without a terminal, `rh WORDS` that
matches several repos names up to five and exits 2, and one that matches none exits 1.

Exit codes: 0 done, 1 failed, 2 bad usage, 3 nothing chosen (you quit). `rh` leaves the shell where it
was for every exit code except 0.

## Keys

| Key | Action |
|---|---|
| `Up`/`Down`, `j`/`k` | Move |
| `Enter` | Go to the selected repo and close |
| `o` | Open the selected repo in VS Code (the list stays open) |
| `f` | Fetch the selected repo |
| `F` | Fetch every repo that has been read. The result says how many were skipped because they could not be read or were still being read |
| `/` | Filter by name. `Enter` keeps the filter, and a second `Enter` goes there. `Esc` clears it |
| `r` | Look for repos again |
| `?` | Help |
| `q`, `Ctrl+C` | Quit; the folder stays as it was |

Fetches run up to four at a time, once per git folder: a repo and its worktrees share one fetch. If you
leave while fetches are running, `repohop` waits for them, because ending git in the middle can leave a
lock file in the repo. `Ctrl+C` a second time leaves at once. If fetches were still running when it
ended, it says so on stderr. A fetch that failed while it
waited is told on stderr too, because the screen is gone.

## What the list shows

```
 repohop                                                    18 repos  3 need attention
 REPO               BRANCH        CHANGES   SYNC         LAST COMMIT
>bakery_ai_shop     main          4 files   2 to push    yesterday
```

- **CHANGES** counts changed files plus new files. A new folder counts once, however many files are in it.
  Merge conflicts are counted in the total and named: `4 files, 1 conflict`. A `*` after it means new files were not counted (see Safety).
- **SYNC** is as of the last fetch. `repohop` does not fetch unless you ask, so `3 to pull` means three
  commits that you know of. The detail line under the table says when the last fetch was.
- **Needs attention** means uncommitted or new files, a merge conflict, commits that exist only on this
  computer, or a repo that could not be checked (`timed out`, `git error`, `not checked`). Being behind, having no
  remote, having no commits and being detached with nothing unpushed do not count. Repos that need
  attention are listed first, then the rest, newest commit first.
- Columns drop out below 72 columns (`LAST COMMIT`) and 56 (`BRANCH`), before any text is cut.

## Config

`%APPDATA%\repohop\config.json` is created on first run:

```json
{ "roots": ["C:\\dev"], "maxDepth": 5, "exclude": ["node_modules"] }
```

- `roots`: folders to search, as full paths. Only `C:\dev` to start. Until a second folder is added, the
  list shows the config file's path with a one-line hint. Write each backslash twice, or use `C:/dev`.
- `maxDepth`: how deep to look, 0 to 20. 0 checks only the roots themselves.
- `exclude`: folder names to skip at any depth, ignoring case.

A repo is any folder with a `.git` entry, file or folder, so worktrees and submodules are listed. Repos
inside repos are found too. Symlinks and junctions are not followed, and one inside a repo is not entered. `repohop` never rewrites the config
file: a mistake in it is reported with its line number, and you fix it by hand.

## `--json`

Always an array, in the order of the list. Field names are stable.

| Field | Meaning |
|---|---|
| `name`, `path` | Folder name and full path |
| `branch` | Branch name, `""` when detached |
| `detached` | `true` when HEAD is not on a branch |
| `upstream` | Upstream branch, `""` when none |
| `sync` | `upToDate`, `ahead`, `behind`, `diverged`, `noUpstream`, `upstreamGone`, `detached`, `noRemote`, `noCommits` or `unknown` |
| `ahead`, `behind` | `null` without a usable upstream |
| `unpushed` | Commits that exist only here; `null` without a remote |
| `changed` | Changed tracked files, conflicts included |
| `untracked` | New files and folders (a folder counts once) |
| `conflicts` | Files with a merge conflict |
| `lastCommit`, `lastFetch` | RFC 3339 time, or `null` |
| `needsAttention` | See above |
| `error` | `""`, or what went wrong with this repo |

When `error` is not empty, `ahead`, `behind`, `unpushed` and the counts are `null`. The output is plain
ASCII (non-ASCII characters are written as `\uXXXX`), so `| ConvertFrom-Json` works in any code page.
`--json` exits 0 even when a repo has an error, and 1 only when no root could be read.

## Safety

A folder is not trusted. Someone may hand you one (an archive, a USB stick, a shared or synced folder), and
everything in it, the `.git` folder included, was made by them. They may want to start a program as you, or to
make Windows open a network path, because Windows then sends your login to that computer. `repohop` is built so
that listing repos does neither.

**Three layers, each of which works without the others.**

1. **No program can start while reading.** Every git command that only reads runs in a Windows job that allows
   one process. Git cannot start a filter, a hook, a pager, a helper or a second git, whatever the repo's
   settings say and however they are spelled. Windows enforces this, not a list of names. At start `repohop`
   finds a `git.exe` that works alone in such a job (Git for Windows' `cmd\git.exe` is a launcher that does not,
   so the real one behind it is used). If none works it stops and says so: it never runs git without the limit.
2. **A closed world.** Before git runs, `repohop` checks that everything git will open is inside the repo's own
   folders, and that nothing in them is a symbolic link or junction. It opens each file one part at a time, each
   part relative to the one before, and reads from the handle it checked. A path that a repo's file names (the
   `gitdir:` line, `commondir`, `objects/info/alternates`, a nested `.git`) must be a plain local path: a drive
   path or a relative one, with no `\\host`, no `\\?\`, no `C:x`, no part that ends in a dot or a space, and no
   device name such as `NUL`. A settings file with an `[include]` is refused before git starts, because git
   follows an include the moment it starts.
3. **Lists.** The repo's own settings must all be on a list of settings known to be harmless: one list for
   reading, a shorter one for fetching. `extensions.*` settings are allowed by name and with a checked value,
   because some carry a place (`extensions.refStorage=files://...` makes git read its refs from there). Your
   own git settings (system and global) are trusted and not checked.

**`not checked`.** A repo that fails a check is never shown as clean. SYNC says `not checked`, CHANGES says `-`,
the repo counts as needing attention, and the line under the table says why: a link inside the git folder, a
path that is not plain, a git folder that is not usable, an include, a setting that is not on the list (the
keys are named), an index name outside the repo, too many entries to check, or `the repo changed while it was
being read` (press `r`). You can still go to such a repo with `Enter`. In `--json` the same row has
`"notChecked": true` and a `reason`. There is no switch to trust a repo: move a setting to your own git config,
or ask for it to be added to the list.

**`*` after CHANGES** (`4 files*`, `clean*`) means new files were not counted, and the line under the table says
why: a junction or link in the repo leads out of it, or into a `.git` folder, or into a place that was not
looked at (an `npm link`ed package leads out, for example), or the repo holds more than 300,000 files and
folders, or part of it could not be listed. Git is then told not to look for new files at all. Changes to
tracked files are still counted, and the folders on the way to every tracked file are still looked at.

**What you may lose.** Repos with an `[include]`, a path setting such as `core.excludesFile`,
`core.attributesFile` or `diff.orderFile`, a section or extension that is not on the list, a link inside `.git`,
quoted alternates, or an index name with `:`, `\` or `..` show `not checked`. So does a repo whose folder name,
or the name of any folder above it, ends in a dot or a space. A repo that is under no folder in `roots` is
reached from its drive letter, so `repohop` needs permission to list the folders above it; without it the repo
shows `not checked` (it fails closed). A fetch from a local folder, a `file:` address or a remote whose name has
odd characters is refused: fetch those by hand.

- Reading uses `git --no-optional-locks`, so git does not write to the repo while looking. Nothing inside
  any `.git` folder changes.
- **Every git filter is turned off while reading and fetching, yours included.** That stops the repo's own
  settings from running programs through the filter, which Git LFS makes possible (`lfs.extension.*`).
  The cost: in a repo that uses Git LFS or another filter, a file that was touched (saved without changing
  it) can show as changed. Nothing is written into `.git` either way.
- **A fetch needs a repo whose own settings are all on the fetch list**: the ordinary clone settings
  (`core.filemode`, `core.autocrlf` and similar), `remote.<name>.url`/`fetch` and similar, `branch.*`, `user.*`,
  everyday settings that are forced off anyway (`core.hooksPath`, `core.fsmonitor`, `core.editor`, `filter.*`),
  `diff.*` (except the ones that name a program or a file), `gc.*`, `maintenance.*`, `blame.*`, `gpg.format` and
  a few `fetch.*` settings such as `fetch.prune`. Anything else, such as `http.*`, `url.*.insteadOf`,
  `remote.*.proxy`, `credential.*`, `core.sshCommand`, `fetch.bundleURI` or `include.path`, can run a program
  or send your login to a server the repo chose, and a setting for one address beats anything this tool could
  force, so the fetch is refused. The message names the keys. If you trust the repo, run `git fetch` there
  yourself. A remote's address must be a server (`https://`, `http://`, `ssh://`, `git://`, or `user@host:path`)
  and its name a plain name; a remote that is a local folder or a network path is refused.
- **While a fetch runs, the repo's settings files are held open** so that nothing can change them between the
  check and the fetch. Another git command that writes settings in that repo fails until the fetch ends.
- **A fetch picks its remote itself**: the remote of the current branch, else the only remote, else `origin`.
  With none of these it fetches nothing and says so. A repo with a file in `.git/remotes` or `.git/branches`
  (an old way to name a remote that git still reads) is not fetched.
- Fetch never asks for a login: a missing login shows as an error, not as a hidden prompt. It cannot run in the
  one-process job, because it needs ssh and a login helper, so it rests on the fetch list and the held files.
- Each repo has 10 seconds to be read and 60 to be fetched. A slow repo shows `timed out` and does not
  hold up the others. The limit ends git and everything git started. Before `repohop` ends it waits a
  moment for any git that is not yet under that control, so none is left behind.
- Only `git.exe` is run, never a `git.cmd` or `git.bat`.
- `o` starts `Code.exe` directly, never `code.cmd`, so `&` or `%` in a folder name cannot run as a command.
- If `APPDATA` is not set, `repohop` says so and stops, instead of putting a config file in the current
  folder.

**Known limit.** If another account or a sync program changes a repo while `repohop` is reading it, `repohop`
notices afterwards and shows the repo as not checked, but a contact may already have happened. No program can be
started that way. A drive letter that Windows maps to a network share counts as local: you set it up, and your
login goes there already.

## Notes

- Git refusing a repo owned by another account is shown as git's own message. `repohop` never changes git
  settings.
- Repos under OneDrive can be slow or not downloaded. They are off by default; add the folder to `roots`
  if you want them.
- `rh` makes an empty temp file, passes it to `repohop` with a hidden option, and reads the chosen folder
  from it. It uses `Set-Location -LiteralPath`, so names holding `[` or `'` work.
