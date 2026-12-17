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
  Merge conflicts are counted in the total and named: `4 files, 1 conflict`.
- **SYNC** is as of the last fetch. `repohop` does not fetch unless you ask, so `3 to pull` means three
  commits that you know of. The detail line under the table says when the last fetch was.
- **Needs attention** means uncommitted or new files, a merge conflict, commits that exist only on this
  computer, or a repo that could not be checked (`timed out`, `git error`). Being behind, having no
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
inside repos are found too. Symlinks and junctions are not followed. `repohop` never rewrites the config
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

A repo is not trusted: its own files and settings can make git run a program, write into `.git`, or contact
another computer, and your login goes with the contact.

- Reading uses `git --no-optional-locks`, so git does not write to the repo while looking. Nothing inside
  any `.git` folder changes.
- **No network paths.** Before git runs in a repo, `repohop` reads the repo's `.git` file, `commondir`, config
  files, chain of `objects/info/alternates` and each checked-out submodule's `.git` file, config and
  alternates. If any of them leads to a network path (`\\host`), git is not run there, because Windows would
  contact that host and send it your login. The same goes for `include.path`, `core.worktree`,
  `core.excludesFile`, `core.attributesFile` and `core.hooksPath`. The row shows why. Your own git settings
  are trusted. A repo with more than 2000 submodules is not read.
- **Every git filter is turned off while reading and fetching, yours included.** That stops the repo's own
  settings from running programs through the filter, which Git LFS makes possible (`lfs.extension.*`).
  The cost: in a repo that uses Git LFS or another filter, a file that was touched (saved without changing
  it) can show as changed. Nothing is written into `.git` either way.
- **A fetch needs a repo whose own settings are all on a list of harmless ones**: the ordinary clone
  settings (`core.filemode`, `core.autocrlf` and similar), `remote.<name>.url`/`fetch` and similar,
  `branch.*`, `user.*`, everyday settings that are forced off anyway (`core.hooksPath`, `core.fsmonitor`,
  `core.editor`, `filter.*`), `diff.*` (except the ones that name a program), `gc.*`, `maintenance.*`,
  `blame.*`, `gpg.format` and a few `fetch.*` settings such as `fetch.prune`. Anything else, such as `http.*`,
  `url.*.insteadOf`, `remote.*.proxy`, `credential.*`, `core.sshCommand`, `fetch.bundleURI` or `include.path`,
  can run a program or send your login to a server the repo chose, and a setting for one address beats
  anything this tool could force, so the fetch is refused. The message names the keys. If you trust the repo,
  run `git fetch` there yourself. A remote that is a network path is refused too. Submodules usually have
  `core.worktree` set, which is not on the list, so they are not fetched either.
- **A fetch picks its remote itself**: the remote of the current branch, else the only remote, else `origin`.
  With none of these it fetches nothing and says so. A repo with a file in `.git/remotes` or `.git/branches`
  (an old way to name a remote that git still reads) is not fetched.
- Fetch never asks for a login: a missing login shows as an error, not as a hidden prompt.
- Each repo has 10 seconds to be read and 60 to be fetched. A slow repo shows `timed out` and does not
  hold up the others. The limit ends git and everything git started. Before `repohop` ends it waits a
  moment for any git that is not yet under that control, so none is left behind.
- Only `git.exe` is run, never a `git.cmd` or `git.bat`.
- `o` starts `Code.exe` directly, never `code.cmd`, so `&` or `%` in a folder name cannot run as a command.
- If `APPDATA` is not set, `repohop` says so and stops, instead of putting a config file in the current
  folder.

## Notes

- Git refusing a repo owned by another account is shown as git's own message. `repohop` never changes git
  settings.
- Repos under OneDrive can be slow or not downloaded. They are off by default; add the folder to `roots`
  if you want them.
- `rh` makes an empty temp file, passes it to `repohop` with a hidden option, and reads the chosen folder
  from it. It uses `Set-Location -LiteralPath`, so names holding `[` or `'` work.
