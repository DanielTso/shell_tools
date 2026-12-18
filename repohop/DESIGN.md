# repohop: design

Status: **approved, built** (2026-12-17). Some hands-on checks are still open. Shared rules are in [ARCHITECTURE](../docs/ARCHITECTURE.md).
A second version of the repo trust rules is at the end of this file. Daniel approved it on 2026-12-18. It is built, except the screen and `--json` (tasks B11 and B12 of `docs/plans/2026-12-18-trust-v2.md`).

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

## Repo trust, version 2

Status: **approved** (2026-12-18), built (the screen and `--json` separately). It replaces "Repos are not trusted" and the fetch rules
above, and the matching rows under Risks. The plan with exact names and signatures comes next.

Daniel's answers to the open questions:

1. Repos that show `not checked` until their settings are added to the read list: accepted. There is no
   "trust this repo" switch.
2. Repos with a link leading out, such as an `npm link`ed package: count new files with `*`, do not refuse.
3. Settings files held during a fetch, so another git command writing settings there fails: accepted.
4. Changes made during a read: notice them afterwards. Do not hold files on every refresh.
5. The new shared package `internal/nolink` and the two sentences in ARCHITECTURE.md: approved.
6. The proposed SECURITY.md wording: approved.
7. The four new `--json` fields (`notChecked`, `reason`, `newFilesCounted`, `note`): approved.
8. A second wall that runs git with a throwaway network login: not now.

### Why a new version

A security scan (commit `058cf66`, findings F1 to F18, F21, F25, F26, F28) showed that version 1 has many
gaps. Version 1 lists the dangerous things and blocks each one by name. Every gap is a thing the list
missed, or a name that reads differently in Go than in git. Patching each gap would leave the next one
open. Version 2 turns it round: it lists what is known to be harmless and refuses the rest.

### Threat model

- **Who.** Someone gives the user a folder: an archive, a USB stick, a shared or synced folder. The folder
  ends up under one of the roots. Everything inside it was made by the attacker, the `.git` folder included.
- **What they want.** To start a program as the user. Or to make Windows open a network path, because
  Windows then sends the user's login (an NTLM response) to that server, where it can be cracked or reused.
- **When.** Just by being listed. The user types `rh` and reads nothing else. A fetch (`f`, `F`) is a
  second, smaller door, because the user asked for it.
- **Trusted.** The user's own git settings (system and global), the roots the user typed, and everything on
  the disk outside the folder. A drive letter that Windows maps to a network share counts as local: the user
  set it up, and the login goes there already.
- **Not fully covered.** Someone who can change the folder *while* `repohop` reads it, such as another
  account or a sync program. See "Stays open".

### The approach

Three layers. Each one works without the others.

1. **No program can start while reading.** Every git command that only reads runs in a Windows job that
   allows one process. Git cannot start a filter, a hook, a pager, a helper or a second git, whatever the
   repo's settings say and however they are spelled. Windows enforces this, not a list of names.
2. **Closed world.** Before git runs, Go checks that everything git will open is inside the repo's own
   folders, and that nothing in there is a link. Paths that the repo's files name must be plain local
   paths. Go reads these files through a handle it has checked, never through a path it checked earlier.
3. **Allow-lists.** The repo's own settings must all be on a list of settings known to be harmless. One
   list is for reading. A shorter one is for fetching. Anything else: the repo is shown as `not checked`.

A repo that fails a check is never shown as clean. It is shown as `not checked`, with the reason.

**Rejected: read the repo in Go and never run git for status.** Reading the branch is easy. Counting
changed and new files means reading the index, the objects and packs, and applying every `.gitignore` rule
and line-ending setting the way git does. That is a second git. Its mistakes would show a wrong state as if
it were right, and a parser of attacker-made files is a new place for bugs. A library (go-git) is known to
disagree with git on line endings and is a large new dependency.

**Rejected: give git a private copy of the git folder.** Git has no switch to ignore a repo's own settings
file. The only way to control it fully is to build a temporary git folder with settings that `repohop`
wrote, and point git at it. This closes the settings problems and the "changed while reading" problem. But
refs, the index, shallow and sparse files, worktrees and newer storage formats all have to be mirrored
correctly, or the state is wrong without any sign. It also writes copies of repo data, addresses with
tokens included, into the temp folder.

**Rejected: hold the settings files locked while reading.** It stops changes during a read. But every
refresh would briefly lock a file in every repo, and a git command of the user's own that writes settings at
that moment would fail or ask "try again?". It is used for a fetch only (rule 21).

**Changed from the suggested direction.** Refusing every repo that defines a filter is not needed: with
layer 1 no filter can start. It would also hide every repo that uses git-crypt, nbstripout or a local Git
LFS install. Only filter names that cannot be forced off exactly are refused (rule 13).

### What was tested on this machine

Git 2.56.1.windows.2, Go 1.27.5, Windows 11, no Developer Mode, no admin. Throwaway code in the scratch
folder; nothing in this repo was run or changed.

| Question | Result |
|---|---|
| Does a filter named `""` run during `git status`? (F2) | Yes. It needs a changed file of the same size |
| Does a filter named `\xff` survive the forced override that Go passes? (F1, F3) | Yes, the program ran |
| Does a job limited to one process stop it? | Yes. Status still exits 0 and prints the rows. Git says `cannot spawn` on stderr |
| Which `git.exe` works alone in such a job? | `ucrt64\bin\git.exe` and `libexec\git-core\git.exe`. `cmd\git.exe` is a launcher and fails with "Not enough quota" |
| Empty `.git` folder next to `HEAD`, `objects`, `refs` (F10) | Git uses the folder as a bare repo and reads its `config` |
| `safe.bareRepository=explicit` passed through the environment | Git refuses that folder |
| `GIT_WORK_TREE` set, repo found by `-C` | Same status output; `core.worktree` is ignored |
| An index entry with an absolute name or `../` (F13) | `ls-files` lists it. Status looks at the file outside the repo |
| `.git` file in a new, untracked folder (F1, second part) | Status reads it and follows its `gitdir:` line |
| A junction in the work folder | Git for Windows walks into it and reads `.git` files behind it |
| `diff.orderFile` (F16) | Status opens the file as soon as one file is changed |
| `git config --list --no-includes` in a repo with `[include]` | **The include is still followed.** So are `status`, `ls-files`, `rev-parse` and `symbolic-ref`. Git reads settings with includes when it starts |
| Ways to write an include section (15 spellings) | Every spelling git accepts contains the bytes `[include`, in any letter case |
| Opening a path part by part, each relative to the handle before | Works without admin. A junction is seen and not followed. A name ending in a dot is taken as written |
| `os.ReadFile("...\rep.txt.")` | Reads `rep.txt`, a different file. The ordinary Windows calls drop a trailing dot |
| Holding `config` open for reading only | Git can still read it. A write fails. The repo folder cannot be renamed |
| Linked worktree and submodule under all the settings of rule 9 | Status works |
| Names-only walk of the largest local repo (4,417 folders, 46,823 files) | 0.5 to 0.7 s. Its `.git` folder (2,647 entries): 13 to 28 ms. Git status there: 0.1 s |

Not tested, because it needs a privilege this machine does not have, or a second account: symbolic links
(only junctions), files that deny access, and git's check of who owns a repo.

### Rules

Numbers in brackets in the findings table refer to these rules.

**Words used below**

- **Plain path (P).** Text is a plain path when: it is valid UTF-8 with no control character; after `/`
  becomes `\` it is either relative (no leading `\`, no `:`) or starts with a drive letter, `:` and `\`, with
  no other `:`; and no part ends in a dot or a space or is a Windows device name (CON, PRN, AUX, NUL, COM0 to
  COM9, LPT0 to LPT9, with any extension, also with the superscript digits). The same holds for every part of
  the repo's own path: a repo whose folder, or a folder above it, ends in a dot or a space is not checked,
  because the no-link walk opens such a name as written while git and the search follow the Windows rules
  and land in another folder (*added after review, coordinator*). `..` and `.` parts and doubled separators are removed
  by text, against the folder the file is in, before anything is looked at. Everything else is refused:
  `\\host`, `\\?\`, `\??\`, `\\.\`, a leading single `\`, `C:x`, a path that climbs above the drive.
- **Plain name (N).** A nickname for a remote or a filter: 1 to 100 characters from `A-Z a-z 0-9 . _ -`,
  not starting with `.` or `-`.
- **No-link open.** Open a path one part at a time. Each part is opened relative to the handle of the part
  before, with "do not follow". The handle then says what the part is. A part that is a symbolic link, a
  junction or any other "points elsewhere" tag stops the open. Only "not found" means absent. Any other
  error means "cannot be checked", which refuses the repo. What is read comes from the same handle. The
  walk starts at the longest configured root that holds the path, or else at the drive. The root and the
  drive are the only things opened the ordinary way, because the user chose them. The repo folder is
  walked to like any other part, so a repo folder that is swapped for a link after the search found it is
  not followed. *Changed after review (coordinator): this text first said that the walk starts at the repo
  folder. A repo that is under no root is walked from its drive, which needs the right to list the folders
  above it, and fails closed.*

**A. Before any git command (Go only)**

1. `.git` is opened with a no-link open. It must be a regular file or a plain folder.
2. A `.git` file is read the way git reads it: at most 64 KB, it must start with `gitdir: `, and the rest,
   without trailing line ends, is the path. The path must be a plain path (P). It is the git folder.
3. The git folder must look like one: a plain folder with a regular file `HEAD`. `commondir` is absent, or a
   regular file of at most 64 KB whose text is a plain path (P). That gives the common folder, which must
   hold plain folders `objects` and `refs`. If any of this fails, git is not run. Git would otherwise fall
   back to treating the repo folder as a bare repo.
4. The git folder and the common folder are walked, names only. **No entry in them may be a link.** More
   than 500,000 entries: not checked.
5. `objects\info\alternates`, when present: at most 64 KB. Each line that is not empty and does not start
   with `#` must be a plain path (P). A line that starts with `"` is refused, so there is no quoting to get
   wrong. Each folder named is walked like rule 4, and its own alternates file is read the same way, six
   levels deep, with loop protection.
6. `config` must exist in the common folder and be a regular file of at most 4 MB. `config.worktree` in the
   git folder is absent or the same. Neither may contain the bytes `[include`, compared without case. This
   refuses `include` and `includeIf` before git starts, which is the only moment that works.
7. `.gitmodules`, `.gitattributes` and `.gitignore` in the repo folder itself must not be links.
8. A fingerprint is kept of every file read in rules 2, 3, 5 and 6: its SHA-256, or "absent".

**B. How git is run when reading**

9. Every reading command runs with all of these:
   - in a job that allows **one process**. If the job cannot be made, git is not run;
   - `-C <repo>`, `GIT_CEILING_DIRECTORIES` as now, and `GIT_WORK_TREE=<repo>`, so `core.worktree` is never
     used;
   - forced settings, all with fixed ASCII names: `safe.bareRepository=explicit`, `core.fsmonitor=false`,
     `core.hooksPath=NUL`, and for every filter with a plain name (N), in any scope, `clean`, `smudge` and
     `process` empty and `required` false;
   - the cleaned environment of version 1, `GIT_NO_LAZY_FETCH=1`, `GIT_OPTIONAL_LOCKS=0`, no stdin.
10. **Which git.** At start, `repohop` finds `git.exe` on PATH as now. It runs `git version` in a
    one-process job. If that fails, it asks that git for `--exec-path` (in a two-process job, outside any
    repo) and tries `..\..\bin\git.exe` from there the same way, but only when the exec path starts with a
    drive letter (an MSYS2 style `/usr/lib/git-core` would be taken on the current drive; *added after
    review, coordinator*). The first that works is used for
    everything. If none works, `repohop` stops with a message. It never falls back to running git without
    the limit.

**C. Settings**

11. The first git command is `git config --list --show-scope -z`. Its output is the only source of
    settings. Go does not parse config files, so Go and git cannot disagree on what a line means. Settings
    of scope system and global are the user's and are not checked.
12. **Read list.** Every other setting must be on this list, or the repo is not checked. Names are compared
    without case. A subsection must be valid UTF-8 with no control character.

    | Section | Allowed | Extra rule |
    |---|---|---|
    | `core` | `repositoryformatversion`, `filemode`, `bare`, `logallrefupdates`, `symlinks`, `ignorecase`, `precomposeunicode`, `autocrlf`, `eol`, `safecrlf`, `longpaths`, `compression`, `loosecompression`, `quotepath`, `fscache`, `untrackedcache`, `preloadindex`, `sparsecheckout`, `sparsecheckoutcone`, `commentchar`, `commentstring`, `abbrev`, `checkstat`, `trustctime`, `ignorestat`, `protectntfs`, `protecthfs`, `splitindex`, `multipackindex`, `commitgraph`, `bigfilethreshold`, `whitespace`, `hidedotfiles`, `sharedrepository`, `warnambiguousrefs`, `fsync`, `fsyncmethod`, `fsyncobjectfiles`, `packedgitlimit`, `packedgitwindowsize`, `deltabasecachelimit`, `editor`, `pager`, `sshcommand`, `askpass` | none |
    | `core` | `worktree`, `hookspath`, `fsmonitor` | The value must have the form of a plain path (P). Git never uses it: rule 9 |
    | `extensions` | `refstorage`, `objectformat`, `compatobjectformat`, `worktreeconfig`, `preciousobjects`, `relativeworktrees`, `partialclone` | `refstorage` exactly `files` or `reftable`. `objectformat` and `compatobjectformat` exactly `sha1` or `sha256`. The other three are booleans (or have no value). `partialclone` is a plain name (N). Anything else is refused, on the fetch list too. *Changed after review (coordinator): this row first said "everything", but `extensions.refStorage=files://<place>` makes git read HEAD and every ref from that place, and a network path there is opened by every reading command* |
    | `remote.<name>` | everything | `<name>` is a plain name (N) |
    | `remote` | `pushdefault` | |
    | `branch.<name>` | everything | `remote` and `pushremote`: `.` or a plain name (N). `merge`: no control character, `\`, `:` or `..`, and no leading `/` |
    | `submodule.<name>` | `url`, `active`, `branch`, `ignore`, `update`, `fetchrecursesubmodules`, `shallow` | |
    | `submodule` | `active`, `recurse`, `fetchjobs` | |
    | `diff` | `renames`, `renamelimit`, `algorithm`, `context`, `interhunkcontext`, `mnemonicprefix`, `noprefix`, `srcprefix`, `dstprefix`, `relative`, `colormoved`, `colormovedws`, `submodule`, `ignoresubmodules`, `indentheuristic`, `wserrorhighlight`, `statgraphwidth`, `statnamewidth`, `dirstat`, `autorefreshindex`, `suppressblankempty`, `wordregex`, `tool`, `guitool`, `external` | Not `orderfile` |
    | `diff.<driver>` | `xfuncname`, `funcname`, `binary`, `wordregex`, `cachetextconv`, `algorithm`, `textconv`, `command` | |
    | `filter.<name>` | everything | `<name>` is a plain name (N), so rule 9 forces it off |
    | whole sections | `status`, `index`, `feature`, `splitindex`, `commitgraph`, `sparse`, `worktree`, `user`, `pull`, `push`, `merge`, `rebase`, `rerere`, `init`, `color`, `column`, `advice`, `log`, `blame`, `format`, `i18n`, `gc`, `maintenance`, `pack`, `fetch`, `receive`, `transfer`, `uploadpack`, `commit`, `tag`, `gpg`, `credential`, `http`, `url`, `alias`, `mergetool`, `difftool`, `sequence`, `stash`, `help`, `interactive`, `notes`, `grep`, `clean`, `checkout`, `sendemail`, `versionsort`, `trailer`, `gui`, `gitg`, `lfs`, `gitflow`, `tgit`, `bugtraq`, `svn`, `svn-remote` | |

    Why whole sections are safe to read with: no program can start (rule 9), and the reading commands
    (`config`, `ls-files`, `status`, `rev-list`, `rev-parse`, `symbolic-ref`) do not open a path that these
    sections name. The sections those commands do take paths from (`core`, `diff`, `include`) are listed
    name by name or refused. Not on the list, and so refused: `include`, `includeIf`, `core.excludesFile`,
    `core.attributesFile`, `diff.orderFile`, `safe`, `trace2`, `fsmonitor`, `mailmap`, `protocol`, and any
    section nobody has looked at.
13. A filter whose name is not a plain name (N), in the repo's own settings, refuses the repo. That covers
    the empty name and names that are not valid UTF-8.

**D. The index and submodules**

14. `git ls-files --stage -z` lists the index. Every name must be a plain relative name: not empty, no
    leading `/`, no `\`, no `:`, no control character, no part that is empty, `.` or `..`, and no part
    ending in a dot or a space. A sparse folder entry (mode 040000) may end in one `/`.
15. Each submodule entry (mode 160000) that is checked out gets rules 1 to 6 for its own folder, as now.
    More than 2000: not checked. Status keeps `--ignore-submodules=dirty`.

**E. New files**

16. To count new files, git walks the work folder, and it reads any `.git` it meets in a new folder. So Go
    walks the work folder first, names only, not entering links and not entering `.git` folders:
    - a nested `.git` must not be a link. If it is a file that starts with `gitdir: `, its path must be a
      plain path (P) reached without a link, and a `commondir` file in that folder must be the same.
      Otherwise the repo is not checked. A nested `.git` that is only incomplete is left alone: git treats
      such a folder as an ordinary one;
    - a link whose stored target is not a relative path or a drive path (`\??\X:\...`) is refused: the repo
      is not checked;
    - a junction or a symbolic link to a folder is "a way out" unless its target is a folder that this walk went
      into. That refuses a target outside the repo folder, and also a target inside a `.git` folder (git follows
      a junction and reads a `.git` file behind it, and the walk never enters a `.git` folder), compared by
      long names so that `GIT~1` and another letter case do not get past it. *Changed after review
      (coordinator): this first said "outside the repo folder".*
17. If the walk finds no way out and ends within 300,000 entries, status runs with
    `--untracked-files=normal`. Otherwise it runs with `--untracked-files=no`, which makes git walk nothing,
    and the row says that **new files were not counted**, and why. When the walk did not finish (too many
    entries, or a folder that could not be listed), git still follows a `.git` file in a folder that took the
    place of a tracked file, so every folder on the way to a tracked path is looked at through a no-link
    open: a link is refused, a folder is judged like a nested `.git`, and a look that fails for any reason
    but "not there" refuses the repo. *Added after review (coordinator).*

**F. After reading**

18. `git rev-parse --path-format=absolute --absolute-git-dir --git-common-dir` must name the same two
    folders Go found (compared without case). If not: not checked.
19. The fingerprints of rule 8 are taken again. The index file's size and date are compared with those
    before rule 14. If anything differs, the result is thrown away and the row says
    `changed while it was being read`. `r` reads it again.
20. The last fetch date is read from `FETCH_HEAD` in the folders Go found, through a no-link open.

**G. Fetching**

A fetch needs programs (ssh, the login helper), so it cannot run in a one-process job. It depends on the
settings list, and on these:

21. Rules 1 to 14 run first. Then the files of rule 8 are **opened and held** so that they cannot be
    written, replaced or renamed until git fetch has ended. The settings are read after the hold starts.
    With `extensions.worktreeConfig` on and no `config.worktree`, the fetch is refused.
22. **Fetch list.** Every repo setting must also be on the fetch list of version 1, with these changes:
    - `diff`: only the names of rule 12, without `external`, `tool`, `guitool`, `textconv` and `command`;
    - a remote's name must be a plain name (N), so git can never take the name itself for an address;
    - `remote.<name>.url` must be a server address: `http://`, `https://`, `ssh://` or `git://` with a host,
      or `user@host:path` with a host of two or more characters. No local path, no `file:`, no `\`;
    - `remote.<name>.promisor` only on a remote that has such a url, and `extensions.partialClone` must be
      the name of one.
23. `GIT_ALLOW_PROTOCOL` is `git:http:https:ssh` for a fetch. `file` is gone.
24. The rest is as in version 1: the remote is chosen in Go, old `remotes` and `branches` files refuse the
    fetch (the walk of rule 4 reports them), and the message names what was refused.

### How it is shown

```
 repohop                                    18 repos  3 need attention  2 not checked
 REPO               BRANCH        CHANGES   SYNC         LAST COMMIT
>unzipped-thing                   -         not checked
 bakery_ai_shop     main          4 files*  2 to push    yesterday
 recipe-box         main          clean     up to date   2 months ago

 Not checked: the repo's own settings include one that repohop does not know to be harmless: diff.orderfile
```

- A refused repo shows `not checked` under SYNC and `-` under CHANGES. It counts as needing attention, as
  an unreadable repo does now. The detail line starts with `Not checked:` and gives the reason. A git
  failure keeps `git error`, and a time limit keeps `timed out`.
- New files not counted: CHANGES ends in `*` (`4 files*`, `clean*`), never plain `clean`. The detail line
  says `* New files were not counted:` and why. This alone does not count as needing attention.
- Moving to a repo that was not checked still works. `repohop` only changes folder.
- `--json` keeps every field. Four are added: `notChecked` (true or false), `reason` (one of `link`,
  `path`, `gitFolder`, `include`, `settings`, `indexName`, `tooBig`, `changed`, or `""`), `newFilesCounted`
  (true or false) and `note` (the sentence about new files, or `""`). For a refused repo `sync` stays
  `"unknown"`, `error` holds the sentence, and the counts are `null`. With new files not counted,
  `untracked` is `null`.

Reasons, as shown (each names the file, key or entry):

| `reason` | Sentence |
|---|---|
| `link` | `<path> is a link, and repohop does not follow links inside a repo` |
| `path` | `<file> names a path that is not a plain local path: <text>` |
| `gitFolder` | `<path> is not a usable git folder` |
| `include` | `<file> includes other settings files` |
| `settings` | `the repo's own settings include one that repohop does not know to be harmless: <keys>` |
| `indexName` | `the index names a file outside the repo, or one Windows cannot hold: <name>` |
| `tooBig` | `the git folder has more than 500,000 entries, which is too many to check` |
| `changed` | `the repo changed while it was being read; press r to read it again` |

### Findings and the rule that closes each

| Finding | What it was | Closed by |
|---|---|---|
| F1 (a) | Filter named with bytes that are not UTF-8 runs | 9 (one process), 13 |
| F1 (b) | `.git` in a new folder is followed to a share | 16, 17 |
| F1 (c) | Filter added after the settings were read | 9: it cannot start. 19 notices the change |
| F2 | Filter named `""` runs | 9, 13 |
| F3 | Same as F1 (a) | 9, 13 |
| F4 | `\??\UNC\host` opened by Go | P, no-link open |
| F5 | Include inside an include | 6: no include at all. The test above shows version 1's first step followed includes too |
| F6 (F33, F36, F38, F32) | Links inside the git folder | 1, 4, 20 |
| F7 | Quoted alternates entry | 5: quoted lines refused |
| F8 | Local remote that leads to a share | 22: no local remote. 23 |
| F9 | Remote named like a path; settings changed before the fetch; local remote | 22 (plain name), 21 (held files), 22 |
| F10 | Bad `.git` folder, bare fallback | 3, 9 (`safe.bareRepository`), 18 |
| F12 | `.git` is a link to a file | 1 |
| F13 (F37) | Index names outside the repo | 14 |
| F14 (F41) | `C:x` and `\x` paths | P |
| F15 | Link whose tag cannot be read | No-link open: the handle gives the tag, and any error refuses |
| F16 (F34) | `diff.orderFile` | 12 |
| F17 | `file:///%2F/host` | 22: no `file:` |
| F18 | Promisor remote named like a path | 22, 23 |
| F21 | Path setting through a link | 12: no setting that git opens a path from is allowed |
| F25 | Link with a raw NT target | 4 and no-link open: links are not followed, so targets are not read. 16 for the work folder |
| F26 | Path not cleaned before the walk | P: cleaned by text first |
| F28 | Any error taken as "not there" | No-link open: only "not found" is absent |

F27 belongs to `lockhound` and is in its DESIGN.

### What users lose

Said plainly, compared with today:

- **Some of your own repos may show `not checked`.** A repo whose own settings file has an `[include]`, a
  path setting such as `core.excludesFile`, `core.attributesFile` or `diff.orderFile`, or a section that is
  not on the read list. The message names the keys. The fix is to move the setting to the global file, or
  to add the key to the list in a later version. There is no "trust this repo" switch in version 2.
- **Repos with a link inside `.git`**, a `.git` that is reached through a link, or quoted alternates: not
  checked.
- **Repos whose index holds names with `:`, `\` or `..`**: not checked. Windows cannot check those files
  out anyway.
- **New files are not counted** (`*`) in a repo with a junction or folder link that leads out of it, such
  as an `npm link`ed package, and in a repo with more than 300,000 files and folders.
- **Git LFS, git-crypt, nbstripout: no change.** They are checked as now. A file that uses a filter can
  still show as changed after it is touched.
- **Fetch refuses more:** remotes that are a local folder or `file:`, and remote names with characters
  outside the plain set. While a fetch runs, another git command that writes settings in that repo fails.
- **Speed.** About 20 ms more per repo for the git folder. A repo with a large `node_modules` takes about
  half a second longer per 50,000 files. One git command fewer is run per repo than now.
- **Odd git installs.** If no `git.exe` can run alone in a one-process job, `repohop` says so and lists
  nothing.

### Code layout

- `internal/nolink` (new, shared with `lockhound`): the no-link open, reading and listing through a handle,
  reading a link's stored target from its handle. **This is a change to the shared architecture**:
  ARCHITECTURE.md needs the package in its list, and "Walking folders" needs the sentence "open what you
  checked through the same handle". This file does not edit ARCHITECTURE.md.
- `repohop/trust.go`: rules 1 to 8, 12 to 14, 16 and 19 as plain Go over a small file-system interface, so
  tests use fakes and can assert that nothing was opened.
- `repohop/trust_windows.go`: that interface on top of `internal/nolink`.
- `repohop/job_windows.go`: the process limit, and finding the real git (rule 10).
- `repohop/gitenv.go`: the two lists. `repohop/netpath.go` goes away: `isNetworkPath`, `reachesNetwork`,
  `resolve` and the config parser are no longer used.

### Tests the builder must write

Tests that need a network path never contact one: they use the fake file system and assert the refusal and
that nothing below the bad part was opened. Programs that tests start are the test binary itself, writing a
marker file in `t.TempDir()`. Symbolic-link tests run only where the test can create one, and say so when
they skip.

Path and name rules

- `TestPlainPath`: table. Accepts `sub\x`, `..\.git\modules\a`, `C:\a\b`, `c:/a/b`. Refuses `\\h\s`,
  `//h/s`, `\\?\C:\a`, `\??\UNC\h\s`, `\??\C:\a`, `\\.\C:`, `\a`, `C:a`, `C:a\..\b`, `a:b`, `a.\b`, `a \b`,
  text with a NUL, a newline or bytes that are not UTF-8, and `..` above the drive.
- `TestPlainPathIsCleanedFirst`: `C:\r\x\..\lnk`, `C:\r\\a`, `C:\r\.\a` give `C:\r\lnk`, `C:\r\a`, `C:\r\a`.
- `TestPlainName`: accepts `origin`, `git-crypt`, `my_fork.2`. Refuses `""`, `-x`, `.x`, `a/b`, `//h/s`,
  `a b`, `\xff`, a name of 101 characters.

`internal/nolink` (live, in a temp folder)

- `TestOpenStopsAtAJunction`: a file reached through a junction is not opened, and the error names the part.
- `TestOpenTakesNamesAsWritten`: with `rep.txt` and `rep.txt.` side by side, each is read as itself.
- `TestOpenOnlyNotFoundIsAbsent`: a missing part gives "not found". A part that cannot be opened gives a
  different error.
- `TestOpenReadsThroughTheCheckedHandle`: after the open, the file is swapped for another; the read still
  returns the first content.
- `TestOpenStopsAtASymlink`: the same as the junction test, where a symbolic link can be made.

Before git

- `TestGitFileMustStartWithGitdir`: a `.git` file whose second line is `gitdir:` is refused (`gitFolder`).
- `TestGitFilePathMustBePlain`: one case per refused form of `TestPlainPath`, reason `path`, nothing opened.
- `TestGitEntryMayNotBeALink`: `.git` as a link to a file and to a folder, reason `link`.
- `TestEmptyGitFolderIsRefused`: empty `.git` beside `HEAD`, `objects`, `refs` and `config`: reason
  `gitFolder`, and git is not run (F10).
- `TestCommondirMustBePlain`: `\\h\s`, `C:x\..\evil`, `\evil`: reason `path`.
- `TestLinkInsideGitFolderIsRefused`: one case each for `config`, `HEAD`, `index`, `FETCH_HEAD`,
  `objects\info`, `refs\heads\x`, a loose object and `packed-refs` as a link.
- `TestAlternatesQuotedLineIsRefused`: `"\\\\h\\s"x` and a quoted line: reason `path` (F7).
- `TestAlternatesChainIsWalked`: a plain chain of three passes; a link in the third folder refuses.
- `TestIncludeBytesAreRefused`: `[include]`, `[INCLUDE]`, `[includeIf "gitdir:**"]`, an include after a
  comment, after another section on the same line, after a NUL, and in `config.worktree`: reason `include`,
  and git is not run.
- `TestIncludeSpellingsGitAccepts` (live): for each spelling in the table above, either git refuses the
  file or the bytes `[include` are in it. This keeps the byte test honest when git changes.
- `TestTooManyEntriesIsRefused`: with the limit lowered, reason `tooBig`.

Running git

- `TestReadingGitCannotStartAProgram` (live): repos with filter `x`, filter `""` and filter `\xff`, each
  with a changed file of the same size. With rule 13 switched off for the test, status is read, and the
  marker file does not exist. This is the test for F1, F2 and F3.
- `TestNoGitWithoutTheLimit`: when the job cannot be made, no process is started.
- `TestRealGitIsFound` (live): from a PATH that holds only the launcher, the git that is used runs alone in
  a one-process job.
- `TestBareFallbackIsOff` (live): git run as in rule 9 in the folder of `TestEmptyGitFolderIsRefused`
  fails, and does not read the planted `config`.
- `TestWorktreeSettingIsNotUsed` (live): with `core.worktree` set to another repo, the state is that of the
  row's own folder.
- `TestWorktreeAndSubmoduleAreRead` (live): a linked worktree and a checked-out submodule give a state.

Settings

- `TestReadList`: table. Passes: the settings of a fresh clone, Husky's `core.hooksPath=.husky/_`, a
  submodule's `core.worktree=../../../sub`, `branch.x.vscode-merge-base`, `remote.origin.push`, local
  `filter.lfs.*`, `filter.git-crypt.*`, `lfs.https://h/x.access`, `core.sshCommand`, `http.sslVerify`.
  Refused, reason `settings`: `diff.orderFile`, `core.excludesFile`, `core.attributesFile`,
  `core.worktree=//h/s`, `core.hooksPath=\\h\s`, `include.path`, `safe.directory`, `foo.bar`,
  `remote.//h/s/x.url`, `remote.a b.url`, `filter..clean`, `filter.\xff.clean`, `branch.x.remote=//h/s`,
  `branch.x.merge=refs/heads/../../x`.
- `TestFetchListIsInsideReadList`: every setting the fetch list accepts, from a fixed set of samples, is
  accepted by the read list.
- `TestUserSettingsAreNotChecked`: the same keys in scope global pass.
- `TestScanStopsOnAnOrderFile` (live): a repo with `diff.orderFile` and a changed file shows `not checked`,
  and status was not run (F16).

Index and new files

- `TestIndexNames`: table. Refused: `//h/s/x`, `/x`, `C:/x`, `a/../x`, `../x`, `a\b`, `a//b`, `a./b`,
  `a:b`, a name with a newline. Passes: `a/b.txt`, names with spaces and non-ASCII letters, and `dir/` with
  mode 040000.
- `TestScanStopsOnAnOutsideIndexName` (live): an index written by the test with an entry `../outside/o.txt`
  shows `not checked`, and status was not run (F13).
- `TestNestedGitFileIsChecked`: a new folder with `.git` reading `gitdir: \\h\s` refuses the repo, with
  nothing opened. One with a plain local `gitdir:` passes.
- `TestWayOutTurnsNewFilesOff` (live): a junction in the work folder to a folder outside it. Status is run
  with `--untracked-files=no`, tracked changes are still counted, and the row has the note.
- `TestJunctionInsideTheRepoIsFine` (live): a junction to a folder inside the repo keeps new files counted.
- `TestWalkLimitTurnsNewFilesOff`: with the limit lowered, the same as a way out.

After reading

- `TestChangedSettingsDiscardTheResult`: the fake changes `config` between the first and the last
  fingerprint: reason `changed`, no state.
- `TestGitMustAgreeOnTheFolders`: when rev-parse names another folder, reason `gitFolder`.
- `TestLastFetchDoesNotFollowLinks`: `FETCH_HEAD` as a link gives no date and opens nothing behind it.

Fetch

- `TestFetchRefusesLocalRemotes`: `.git/upstream`, `C:/x`, `../x`, `file:///C:/x`, `file:///%2F/h/s/r`,
  `//h/s/r`, `c:x`: refused, git fetch not run (F8, F9, F17).
- `TestFetchAcceptsServerAddresses`: `https://github.com/a/b`, `git@github.com:a/b.git`,
  `ssh://git@h:22/a/b`.
- `TestFetchRefusesOddRemoteNames`: `//h/s/x`, `\\h\s\x`, a name with bytes that are not UTF-8 (F9).
- `TestFetchRefusesPromisorWithoutUrl` and `TestFetchRefusesPartialCloneOfUnknownRemote` (F18).
- `TestFetchHoldsTheSettingsFiles` (live): while the fake git runs, a write to `config` fails, and it works
  again afterwards.
- `TestFetchEnvironmentHasNoFileProtocol`.

Display

- `TestNotCheckedRow`: SYNC `not checked`, CHANGES `-`, the detail line, counted in the header and under
  "need attention".
- `TestNewFilesNotCountedRow`: `clean*` and `4 files*`, the detail line, not counted as needing attention.
- `TestJSONNotChecked` and `TestJSONNewFilesNotCounted`: the four new fields, plain ASCII.

### Proposed wording for SECURITY.md

Not edited here. The third example would become:

```
- a folder that makes `repohop` start a program just by being listed
- a folder that makes `repohop`, or the git it runs, open a network path, contact a server or send a
  login while it lists repos
- a fetch in `repohop` that starts a program the repo chose, or sends a login somewhere the repo's own
  settings chose

Known limit: if another account or a sync program changes a repo while `repohop` is reading it,
`repohop` notices afterwards and shows the repo as not checked, but a contact may already have
happened. No program can be started that way.
```

### Stays open

- **Changes during a read.** Layer 1 holds: no program starts. For network paths, rule 19 only notices
  afterwards. Holding files during every read was rejected above; Daniel can ask for it.
- **Fetch has no process limit.** It rests on the fetch list and the held files.
- **Git's own data files.** Pack lists, the reftable list and similar files hold names that Go does not
  read. With no link inside the git folders, such a name can only reach another local file. A link placed
  somewhere else on the disk by someone else is outside this model.
- **No second wall for network paths.** There is no Windows switch that stops one process from reaching a
  share. One idea was not tested: running git with a throwaway login for network use (as `runas /netonly`
  does), so that a missed path would leak nothing useful. It needs the Secondary Logon service and writes a
  logon event per run.
- **Three things rest on reading git's code, not on a test here:** git does not walk into ignored folders,
  git does not follow a symbolic link to a folder, and git still checks who owns a repo when
  `GIT_WORK_TREE` is set.
- **Symbolic links** could not be made on this machine. Their tests run on machines that can.
- **The read list will need additions.** The first hands-on run on real repos decides which.

### Acceptance, version 2

- [x] No repo setting, filter name or file can make a read start a program (`TestReadingGitCannotStartAProgram`, with a control without the limit; `TestScanRunsNoRepoPrograms`, `TestScanRunsNoLFSExtension`)
- [ ] A repo with an include, a link in `.git`, a path that is not plain, an unknown setting or an outside
      index name shows `not checked` with its reason, and is never shown as clean
      (open: `State` returns the reason, proved by `TestScanStopsOnAnOrderFile`, `TestScanStopsOnAnInclude`,
      `TestScanStopsOnAnOutsideIndexName`, `TestScanStopsOnAGitFileThatIsNotPlain`, `TestScanStopsOnAJunctionInsideGit`,
      `TestRefStorageWithAPlaceIsRefused`; the text on the screen and in `--json` are tasks B11 and B12)
- [ ] Every finding in the table above has a test that fails on today's code and passes after
      (open: the tests exist, see "Tests the builder must write"; each was seen red before its code, but not
      re-run against the version 1 code)
- [x] A fresh clone, a Husky repo, a Git LFS repo, a linked worktree and a submodule are all checked (`TestStateCounts`, `TestHuskyRepoIsRead`, `TestScanRunsNoLFSExtension`, `TestFetchWithLFSStillWorks`, `TestWorktreeAndSubmoduleAreRead`)
- [ ] A repo with an `npm link`ed package shows its tracked changes and `*`
      (open: tracked changes and the note are proved by `TestWayOutTurnsNewFilesOff` and
      `TestJunctionIntoAGitFolderTurnsNewFilesOff`; the `*` on the screen is task B11)
- [ ] Reading the repos under `C:\dev` takes no more than one second longer than today (hands-on)
- [ ] A fetch from a local folder is refused, and a fetch from GitHub still works (hands-on; the refusal is proved by `TestFetchOfALocalRemoteIsNotStarted`, and a fetch over http from 127.0.0.1 by `TestFetch`)
