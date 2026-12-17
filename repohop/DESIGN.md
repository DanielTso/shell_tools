# repohop: design

Status: **approved, built** (2026-12-17). Some hands-on checks are still open. Shared rules are in [ARCHITECTURE](../docs/ARCHITECTURE.md).

## Brief

**Problem.** Projects are spread out: some under `C:\dev`, more under OneDrive, several nested deep or
archived. It is hard to remember where each one is, and easy to leave work
uncommitted or unpushed.

**Solution.** Type `rh`, see every repo and its state, pick one, and the terminal moves there.

**Success.** Any project is a few keystrokes away, and forgotten work is visible at a glance.

## Scope

**In v1**
- Find repos under configured folders
- Show branch, uncommitted changes, unpushed and unpulled commits, and last commit date
- Filter by name, and sort with repos that need attention first
- Move the current PowerShell to the chosen repo
- Fetch on request, for one repo or all
- Plain output: `--json`

**Not in v1**
- Committing, pushing, pulling or switching branches. `repohop` never changes your files
- GitHub pull requests or issues
- Cloning or creating repos

## Screen

```
 repohop                                                    18 repos  3 need attention
 REPO               BRANCH        CHANGES   SYNC         LAST COMMIT
>bakery_ai_shop     main          4 files   2 to push    yesterday
 budget-planner     feat/auth     1 file    no upstream  3 weeks ago
 recipe-box          main          clean     up to date   2 months ago

 C:\dev\bakery_ai_shop
 Enter go there   o open in VS Code   f fetch   F fetch all   / filter   q quit
```

`SYNC` reflects the last fetch, and the detail line shows when that was.

## Commands

| Command | Result |
|---|---|
| `rh` | Open the TUI, then move to the chosen repo |
| `rh budg` | Move straight there if only one repo matches, otherwise open the TUI filtered |
| `repohop --json` | Print all repos and their state |
| `repohop init pwsh` | Print the PowerShell function that provides `rh` |

## Architecture

```
config -> find repos -> list at once -> git status per repo (up to 8 at a time) -> fill in rows
choice -> written to a temp file -> rh reads it -> Set-Location
```

**Changing folder.** A program cannot change its parent shell's folder, so a small PowerShell
function does it. `rh` passes `repohop` a temp file path with `--choice-file`, and `repohop` writes
the chosen folder there. A temp file is used instead of stdout because the TUI needs stdout for
drawing. The function removes the temp file afterwards, and uses `Set-Location -LiteralPath` so
folder names containing `[` work.

Setup is one line in the PowerShell profile, which does not exist yet on this machine:

```powershell
Invoke-Expression (& repohop init pwsh | Out-String)
```

`repohop` prints this line but does not edit the profile itself.

**Finding repos.** Config is `%APPDATA%\repohop\config.json`, created on first run:

```json
{ "roots": ["C:\\dev"], "maxDepth": 5, "exclude": ["node_modules"] }
```

- Only `C:\dev` is included to start. The OneDrive folder is one more line in `roots`. Until a second
  folder is added, the TUI shows the config file's path with a one-line hint.
- `.git` can be a folder or a file, so worktrees count.
- Keep looking inside a repo for nested ones, because a project can contain another repo.
- Do not follow symlinks or junctions, using the shared rule on reparse tags.
- If `APPDATA` is not set to a full path, the tool refuses to start the list or `--json`, instead of using a
  relative path. Only a `git.exe` is run, never a `git.cmd` or `git.bat`.

**Reading state.** Run `git --no-optional-locks status --porcelain=v2 --branch` in each repo, plus
`git rev-list -1` for the date. `--no-optional-locks` stops git writing to the repo while looking, which
matters in OneDrive. Each repo has a 10 second limit for all its git commands together, and a slow repo
shows `timed out` without holding up the rest. The limit ends git and everything git started.

**Needs attention** means uncommitted changes, commits that exist only on this computer, or a repo that
could not be checked. Being behind, or having no remote at all, does not count.

**Repos are not trusted.** A repo's own files and settings can make git run a program, write into
`.git`, or contact another computer. These rules apply to every git command, in this order:

1. **Network paths.** Before the first git command in a repo, these are read in Go, and a network path in
   any of them (`\\host`, `//host`, or the same behind `file:`) means git is not run there, because Windows
   would contact that host and send it the user's login:
   - the `gitdir:` line of the `.git` file, and the `commondir` file;
   - the config files (`config` and `config.worktree` of the git folder and of the common folder), for
     `core.worktree`, `core.excludesFile`, `core.attributesFile`, `core.hooksPath`, `include.path` and
     `includeIf.*.path`. Git reads `core.worktree` as soon as it starts, before any config command can be
     given. The files are read the way git reads them (comments, quotes, escapes, continuation lines, a
     value on the section line), and a setting that cannot be understood is refused;
   - the whole chain of `objects/info/alternates`, which names object folders that have alternates of their
     own. It is followed like git does, with loop protection, and one level deeper than git goes;
   - every submodule that is checked out. They are listed with `git ls-files --stage` (mode 160000), which
     only reads the index and opens nothing inside a submodule (a test checks this with git's own trace).
     `status` does open each submodule, to read its HEAD, and so follows its `.git` file, so the same files
     are checked first. With `--ignore-submodules=dirty` it opens the first level only (also checked by a
     test), so submodules inside submodules need no check. A repo with more than 2000 submodules is not
     read at all;
   - a link or junction on the way to any of these that points to a network path.

   After that the settings are read in two steps, first without includes and then with them, and checked
   again. The row shows an error that says why. The user's own settings are trusted.
2. **Programs.** While reading and while fetching, `core.fsmonitor` is off and `core.hooksPath` is `NUL`.
   **Every filter that is defined in any scope is turned off**, the user's own included: `clean`,
   `smudge` and `process` are empty and `required` is false. Git LFS is a filter, and git-lfs obeys settings
   of the repo (`lfs.extension.*`) that start programs, and writes into `.git`. A file that uses such a
   filter can show as changed after it is touched. That is better than running a program from the repo.
   A submodule has settings of its own, which are never read: `status` is told `--ignore-submodules=dirty`
   and that is enforced even when the repo's config says `ignore = none`.
3. **The environment** is cleaned: no variable that points git at another repo or adds settings, no
   prompts, no askpass program, only the protocols `file`, `git`, `http`, `https` and `ssh`.

**Fetching** runs only on `f` or `F`, with `GIT_TERMINAL_PROMPT=0` and `GCM_INTERACTIVE=never`, so a
missing login shows as an error instead of a hidden prompt or a surprise login window. The limit is 60
seconds.

A fetch sends the user's login to wherever the repo's address points, and a setting for one address
(`http.<url>.*`, `url.*.insteadOf`, `remote.*.proxy`) beats anything this program can force. So a fetch does
not override the repo's settings, it **refuses**. Before a fetch, every setting whose scope is not system or
global must be on an allow-list of harmless settings. If one is not, nothing is fetched and the message names
the keys, so that the user can run `git fetch` there themselves if they trust the repo.

The allow-list, compared without case:

- `core.`: `repositoryformatversion`, `filemode`, `bare`, `logallrefupdates`, `symlinks`, `ignorecase`,
  `precomposeunicode`, `autocrlf`, `eol`, `safecrlf`, `longpaths`, `compression`, `quotepath`, `fscache`,
  `untrackedcache`, `preloadindex`, `sparsecheckout`, `sparsecheckoutcone`, `commentchar`, and, because
  they are forced off for every git command anyway, `hooksPath`, `fsmonitor` and `editor`
- `remote.<name>.`: `url`, `fetch`, `pushurl`, `tagopt`, `prune`, `prunetags`, `promisor`,
  `partialclonefilter`, `skipdefaultupdate`, `skipfetchall`, `gh-resolved`; and `remote.pushdefault`
- everything under `branch.`, `user.`, `extensions.`, `pull.`, `push.`, `merge.`, `rebase.`, `rerere.`,
  `init.`, `color.`, `status.`, `log.`, `gui.`, `gitg.`, `blame.` and `maintenance.`
- `filter.<name>.*` (all filters are forced off), `diff.*` except `external`, `tool`, `guitool` and
  `<driver>.command` and `<driver>.textconv` (they name a program), `gc.*` except `recentObjectsHook` (a
  program) and `repackFilterTo` (a place to write), `gpg.format` (not `gpg.program`), and from `fetch.`
  only `prune`, `prunetags`, `parallel`, `writeCommitGraph`, `showForcedUpdates`, `output` and `fsckObjects`
- `submodule.<name>.`: `url`, `active`, `branch`, `ignore`, `update`; and `submodule.active`
- `commit.gpgsign`, `tag.gpgsign`, `lfs.repositoryformatversion`

Some of these also need a harmless value, because the setting itself can reach another address or run a
command: `remote.<name>.url` and the forced `core.hooksPath` and `core.fsmonitor` must not be a network path,
`branch.<name>.remote` must be `.` or the name of a remote that has a url (an address there would be fetched
from), and `submodule.<name>.update` must not start with `!` (a command). Everything else is refused,
including `http.*`, `fetch.bundleURI`, `remote.*.mirror`, `credential.*` and `include.path`.

**Which remote.** Git itself would choose a remote when `git fetch` is given none, and in doing so it can
use the old files `.git/remotes/<name>` and `.git/branches/<name>`, which the settings check never sees. So:
a fetch is refused when the `remotes` or `branches` folder in the git folder or the common folder holds any
file; and the remote is worked out in Go (the remote of the current branch, else the only remote, else
`origin` if it is configured) and passed as `git fetch -- <name>`, so that it can never be read as an
option. With no clear remote nothing is fetched, and the message says so.

## Risks

| Risk | Handling |
|---|---|
| OneDrive repos are slow or not downloaded | Off by default, time limit, rows fill in separately |
| Git refuses a repo owned by another account | Show git's message; never change git settings |
| A repo's own settings run a program | Override them while reading, turn off every filter (Git LFS included), and refuse to fetch unless every setting is on the allow-list |
| A fetch sends the user's login to a server the repo chose | Refuse, instead of overriding: URL-specific settings beat overrides |
| A repo points git at a network path | Read the `.git` file, `commondir`, alternates and path settings in Go first, and do not run git there |
| A git is left suspended when the program ends | Wait, for a short time, for every git that is not yet in its job |
| A fetch uses a remote that the settings check never sees (`.git/remotes`, `.git/branches`) | Refuse when those folders hold a file, and choose the remote in Go |
| A submodule's `.git` file, a config file or a chain of alternates points to a network path | Check them in Go before git runs; list submodules with `ls-files`, which opens nothing inside them |
| A repo with unlisted settings, such as a submodule with `core.worktree`, cannot be fetched | Accepted: the message names the keys, and the user fetches by hand |
| `rh` clashes with another command | `init` accepts `--name` to choose a different one |

## Acceptance

- [x] Finds a normal repo, a nested repo and a worktree, and skips excluded folders
- [x] Shows correct counts for changed, new, ahead and behind in test repos
- [x] Handles no commits, no upstream and a detached head without errors
- [x] `rh` moves the shell, including to a folder with spaces or `[` in its name (tested in `pwsh -File`; a real terminal is hands-on check 1)
- [ ] Quitting leaves the shell where it was (tested in parts: `q` and Ctrl+C choose nothing and exit 3, and `rh` stays put after exit 3; the real terminal is hands-on check 2)
- [x] One hanging repo does not block the others
- [x] Nothing inside any repo's `.git` changes after a scan
- [x] A repo's own settings cannot make a scan run a program
- [x] That holds when the user's own settings turn on the Git LFS filter, and the scan still writes nothing into `.git`
- [x] A fetch never sends the user's login to a server that the repo chose through its own settings (local test server, one case each for `http.*`, `http.<url>.*`, `url.*.insteadOf`, `credential.*` and `remote.*.proxy`)
- [x] Git is not run in a repo that points to a network path, and a git that is not yet in its job is waited for before the program ends
- [x] That covers config files read as git reads them, whole chains of alternates, and every checked-out submodule
- [x] A fetch cannot use a remote that comes from `.git/remotes` or `.git/branches`, and a Husky-style repo (`core.hooksPath` with hooks in it) fetches without running a hook
