# lockhound: design

Status: **approved, built** (2026-12-17). Some hands-on checks are still open. Shared rules are in [ARCHITECTURE](../docs/ARCHITECTURE.md).
A second version of the link rules is at the end of this file. Daniel approved it on 2026-12-18; it is built.

## Brief

**Problem.** Windows says "Access is denied", `EBUSY` or `EPERM` without saying who is responsible.
Two real cases: winget could not replace `claude.exe` because it was running, and `pnpm install`
failed in OneDrive folders.

**Solution.** Type `lockhound <path>` and see which process is holding it, and how.

**Success.** A failed install or delete is explained in one command, and the list updates by itself
when the lock clears.

## Scope

**In v1**
- Check a file, or a folder and everything in it
- Find processes with a file open, and processes whose working folder is inside the folder
- Update live, and say clearly when nothing is holding it any more
- Stop one holding process from the TUI, after confirmation, with the same refusals as `portreaper`
- Plain output: `--json`

**Not in v1**
- Forcing a file handle closed inside a running process. It can corrupt that program's data
- Deleting or unlocking files
- Network drives
- Programs that hold only a folder handle, such as a file watcher (see Limits)

## Screen

```
 lockhound  C:\dev\bakery_ai_shop                          checked 4,112 files  live
 PID     PROCESS     HOW              WHERE
>21840   node        working folder   .
 21840   node        file open        .next\trace
 18048   OneDrive    file open        package-lock.json

 Enter details   x stop process   r refresh   q quit
```

When clear: `Nothing found holding this path.` with a note if some processes could not be read.

## Commands

| Command | Result |
|---|---|
| `lockhound <path>` | Open the TUI for that path |
| `lockhound --json <path>` | Print holders as JSON; exit 0 whether or not any are found, but 1 (with the object still printed, and its `checkError` set) when nothing could be checked at all |

With no path, it prints usage and exits 2.

## Architecture

```
path -> true path, without links or short names
     -> file?   -> locks.Holders(file)
     -> folder? -> list files -> locks.Holders in batches -> narrow down hits
                -> winproc working folders inside the path
     -> merge by process -> rows
```

**Why two methods.** The Windows Restart Manager names who has a file open, but returns "access
denied" for folders (tested here). A folder can also be blocked by a program whose working folder is
inside it, with no file open at all. Reading working folders covers that case.

- `internal/locks`: one call takes many files but reports holders for the whole group, not per file.
  Use batches of 100, 8 at a time. Larger batches were no faster here, and results arrive later.
- When a batch has a hit, split it into 8 parts until each file is identified. This took about half the
  time of splitting in two.
- One folder, denied file or path of 260 characters makes the whole batch fail without results. So an
  error also splits the batch, and long paths are passed by their short name.
- `core.go` and `scan.go`: list the folder, run the batches, merge results by PID and start time.
- `tui.go`: shows results as batches finish. Repeats every 2 seconds for a file. For a folder, it
  rechecks known holders and all working folders every 2 seconds, also during a scan. `r` scans again.

**Identity.** Restart Manager and `winproc` report exactly the same start time, so they are matched by PID
and start time. A process that `winproc` cannot read is named by Restart Manager, never by PID alone.

**Own folder.** A tool started inside the folder would block it and list itself. `lockhound` moves its own
working folder to the Windows folder at start and leaves itself out.

**Working folders** are compared by their true path and by whole path parts, because Windows keeps them as
they were typed: in any letter case, as a short name or through a junction.

**Stopping** follows `portreaper`: `winproc.Terminate` with the PID and start time of the row shown, the
same refusals, and the same quit rules. During a stop, only a second Ctrl+C quits, and the program then says
that the stop had not finished. Outside a stop, quitting is immediate, even if a lookup hangs.

**Walking rules:** do not follow symlinks or junctions, which also avoids loops in pnpm's
`node_modules`. Follow the shared rule on reparse tags so OneDrive files are not skipped by mistake. List names only and never open file contents. Stop at 50,000 files and say so.

**Plain output and "nothing could be checked".** `--json` prints the object and exits 1 when something
could not be read and not one file could be answered (an unreadable single file, or a folder in which no
file could be checked). `checkError` then holds the reason, and "no holders" is not an answer. If only
some files could not be read, it exits 0, and `unreadableFiles` and `verifiedFiles` say how much of the
answer is for the files that were really checked. The screen follows: `checked 1 of 4 files` counts only
those, and the empty list says `Nothing found in the files that could be checked.`

## Limits to state in the UI

- Processes of other users and Windows services may need admin to see. Show how many were skipped.
- A program holding only a folder handle is not found in v1. The "nothing found" message says this is
  possible, so it never claims the path is definitely free.
- Online-only OneDrive files are never checked, because checking opens the file. Show how many.
- A file that is only mapped into memory, with its handle closed, is not found.
- The first scan of a folder nobody has opened recently is slow, about 6 ms per file here, most
  likely because Defender scans each file as it is opened. That is 4 to 5 minutes for 45,000 files, and seconds the next
  time. Shallow files are checked first, and the screen shows progress.
- PowerShell's `cd` does not change its process's working folder, so a PowerShell window sitting in
  the folder is correctly not listed.

## Risks

| Risk | Handling |
|---|---|
| Checking OneDrive files triggers downloads | Always skip online-only files, recognized by their attributes just before each check, and show the count. Not tested on a real one, to avoid changing it |
| Large folders are slow | Batches, shallow files first, streamed results, file cap |
| A Windows call hangs | It runs in the background, the header says `not live`, and quitting still works |
| Restart Manager can also shut programs down | Only its lookup calls are used; the shutdown call is never wrapped |

## Acceptance

- [x] A file locked by a test process is reported with the right PID (`TestLiveHolderHasRightPIDAndStart`, `TestLiveLockedFileThreeLevelsDeep`)
- [x] A locked file three levels deep in a folder is found and named (`TestLiveLockedFileThreeLevelsDeep`)
- [x] A process whose working folder is inside the path is reported as `working folder` (`TestLiveWorkingFolder`: as typed, upper case, short name, junction)
- [x] Releasing the lock clears the row within 3 seconds, without a keypress (`TestRealProgramClearsAReleasedLockWithin3Seconds`; hands-on A still to do)
- [x] A folder containing a junction loop finishes (`TestLiveScanWithJunctionLoopFinishes`)
- [ ] An online-only OneDrive file stays online-only after a scan. Shown on a stand-in only: a file with the offline attribute is skipped, counted and keeps the attribute (`TestScanNeverAsksAboutOnlineOnlyFiles`, `TestLiveOfflineFileIsSkipped`). Hands-on B on a real OneDrive file is still to do
- [x] "Nothing found" mentions skipped processes when there were any (`TestTUINothingFoundMentionsSkippedProcesses`)

## Links and exact names, version 2

Status: **approved** (2026-12-18), **built** (2026-12-18); the hands-on speed check is still open. It answers findings F11 (medium), F22, F23, F27
and F29 (low) of the security scan of commit `058cf66`. The matching section for `repohop` is in its
DESIGN, and both share the new `internal/nolink` package. The plan with exact names and signatures comes next.

### The problem in plain words

`lockhound` promises not to follow links and not to touch the network. It keeps that promise at the moment
it looks. The findings are all the same kind of gap: **the thing checked and the thing opened are not the
same thing.**

- The name differs. Restart Manager is given an ordinary Windows path. Windows drops a dot or a space at
  the end of a name, so `report.txt.` is opened as `report.txt`, which can be a link the walk skipped (F11).
- The time differs. A folder is checked, and opened again later by its name. In between, someone who can
  write there can swap it for a link (F23, F27, F29).
- The order differs. A link that also carries the "offline" mark was treated as an online-only file and
  never read as a link (F22).

Who can do this: another account on the same PC, or content the user unpacked. To reach the network the
attacker also needs to make a symbolic link, which needs Developer Mode or admin. A junction can only lead
to another local folder.

### What was tested on this machine

Windows 11, no Developer Mode, no admin. Throwaway code in the scratch folder.

| Question | Result |
|---|---|
| Two files, `rep.txt` and `rep.txt.`. The one with the dot is held open. Ask Restart Manager about `C:\...\rep.txt.` | **0 holders.** It asked about `rep.txt`. So today's answer for such a file is wrong, not only unsafe |
| The same question with `\\?\` in front | 1 holder, the right one. `\\?\C:\...\rep.txt` gives 0 |
| A folder named `sub.` next to `sub` | Same: only the `\\?\` form asks about the right file |
| A path of 388 characters with `\\?\` in front | Fails, exactly as without it. The short name is still needed |
| Ask about a file through a junction | Restart Manager follows the junction and names the holder behind it |
| Open a path part by part, each relative to the handle before, with "do not follow" | Works without admin. A junction is seen and not followed. Names are taken as written |

Not tested: symbolic links, and how often a swap can be timed in practice.

### Rules

1. **Exact names (F11).** `locks.Holders` passes every path with `\\?\` in front, so Restart Manager asks
   about the name as it is written. A path that is then 260 characters or more is swapped for its short
   name, also with `\\?\`. If that is still too long, it is `ErrPathTooLong`, as now.
2. **A link is a link (F22).** When a path is read part by part, the link test comes before the
   online-only test. A link with the offline mark is read as a link.
3. **Nothing below an unread part (F22).** An online-only target keeps the part that was looked at
   separate from what was typed after it. The recheck asks "does it still exist" about the looked-at part
   only. No call ever gets a path with an unread part in it.
4. **List through the handle that was checked (F27).** Each folder is opened one part at a time from the
   target, each part relative to the handle of the one before, with "do not follow", using the shared
   `internal/nolink` package. The handle says whether it is still a plain folder. Its entries are listed
   through that handle. A folder that turned into a link is skipped like any link.
5. **Check again just before asking (F23).** Before each Restart Manager question, and in every recheck,
   the parent folders of a batch are opened again the same way, once each. Each file is then looked up in
   its folder's own listing, through that folder's handle. The file itself is not opened, because opening
   an online-only file could download it. A path that now holds a link, or is one, is left out and counted
   with the files that could not be read, with the reason `a folder in the path became a link`. The
   online-only test uses the same lookup, not a second one by name. A known holder on such a path is
   dropped, not kept as "still held".
6. **Working folders by handle (F29).** A process's working folder is walked the same way from the drive.
   At a link, the target is read from the handle that is already open, and the existing rules decide: a
   network target is never opened, an unknown kind gives "cannot be told". The true path is asked from the
   last handle. Nothing is opened again by name.
7. **No handle is kept.** Every handle is closed before the next step. `lockhound` must never be the
   program that holds the folder it is asked about.

### Findings and the rule that closes each

| Finding | What it was | Closed by |
|---|---|---|
| F11 | Restart Manager opens another name than the one checked | 1 |
| F22 | A link marked offline is not read as a link, and the path is asked about every 2 seconds | 2, 3 |
| F23 | A folder swapped for a link after listing | 5. See "Stays open" |
| F27 (F43) | A subfolder swapped for a link between two levels of the listing | 4 |
| F29 | Working folders checked by name, then opened by name | 6 |

F20 (the `Check with:` hint) is in `lockhound/tui.go` and is not part of this section.

### What users notice

- Files and folders whose names end in a dot or a space are answered correctly. Today they can show
  "nothing found" while they are held.
- No new screen, key or JSON field. A path that turned into a link shows up in the existing "could not be
  read" count, with its reason.
- The listing opens each folder a few more times. It must stay within 10% of today's time on 45,000 files.

### Code layout

- `internal/nolink` (new, shared with `repohop`): open part by part without following, read and list
  through a handle, read a link's target from its handle. **This is a change to the shared architecture**:
  ARCHITECTURE.md needs the package in its list, and "Walking folders" needs "open what you checked through
  the same handle". The note on `locks` needs "paths are passed with `\\?\`, so names are taken as written".
  This file does not edit ARCHITECTURE.md.
- `internal/locks/rm_windows.go`: rule 1, in `fit`.
- `lockhound/links_windows.go` and `source_windows.go`: rules 2, 3 and 6. `lockhound/scan.go`: rules 4 and 5.
  `lockhound/tui.go` is not touched.

### Tests the builder must write

Live tests use only files, junctions and processes the test made, in `t.TempDir()`. No test contacts a
network: a network target is a fake, and the test asserts that nothing was opened.

- `TestLiveHolderOfANameEndingInADot` (`internal/locks`): `rep.txt` and `rep.txt.` side by side. Holding
  the dot file: asking about it names the test, asking about `rep.txt` names nobody. Then the other way.
- `TestLiveHolderInAFolderEndingInADot`: the same for `sub.\g.txt` and `sub\g.txt`.
- `TestFitAlwaysAddsThePrefix`: table. A short path comes back with `\\?\`; a long one as its short name
  with `\\?\`; one that is still too long gives `ErrPathTooLong`.
- `TestLiveLongestPathThatWorks`: finds the longest prefixed path Restart Manager accepts, and fails if it
  is not the number in `maxPathUnits`.
- `TestLinkWithOfflineMarkIsReadAsALink`: an entry that is a symbolic link and carries the offline mark, to
  `\\h\s`: the answer is "network", not "online-only".
- `TestOnlineOnlyTargetIsNotAskedBelow`: for an online-only folder with a typed rest, the recheck asks
  "exists" only about the folder.
- `TestListSkipsAFolderThatBecameALink`: the fake turns a subfolder into a link after its parent was
  listed. Nothing below it is listed, and it is not counted as unreadable.
- `TestLiveListDoesNotEnterASwappedJunction`: a hook between two levels swaps a subfolder for a junction to
  a folder outside the target. No file from outside is listed.
- `TestSearchLeavesOutAPathThatBecameALink`: Restart Manager is never asked about that path, and it is
  counted as unreadable with the reason.
- `TestRecheckDropsAHolderOnAPathThatBecameALink`: the finding is gone after the recheck, even though its
  process still runs.
- `TestLiveRecheckDoesNotFollowASwappedJunction`: a held file is found; the test then swaps its folder for
  a junction to another folder with a held file of the same name. The recheck does not report it.
- `TestCanonicalFolderOpensNothingByNameAgain`: with a fake, after the walk no call takes a path.
  `TestLiveWorkingFolder` (as typed, upper case, short name, junction) still passes.
- `TestCanonicalFolderDoesNotOpenANetworkTarget`: a link to `\\h\s` gives the network stand-in, and
  nothing at or below the target is opened.

### Proposed wording for SECURITY.md

Not edited here. One example would be added:

```
- a folder that makes `lockhound` follow a link out of it, or open a network path
```

### Stays open

- **Restart Manager takes names, not handles.** After rule 5 there is still a moment between the check and
  Restart Manager's own open. It is a few milliseconds instead of seconds or minutes, and it cannot be
  closed without holding the folders open, which rule 7 forbids for good reason.
- Symbolic-link tests run only on a machine that can make one.
- The 10% speed limit is checked by hand on a real folder.

### Acceptance, version 2

- [x] A held file whose name ends in a dot is reported, and its neighbour without the dot is not (`TestLiveHolderOfANameEndingInADot`, `TestLiveHolderInAFolderEndingInADot` in `internal/locks`)
- [x] A folder swapped for a junction after listing is neither entered nor asked about (`TestLiveListDoesNotEnterASwappedJunction`, `TestLiveRecheckDoesNotFollowASwappedJunction`, `TestListSkipsAFolderThatBecameALink`, `TestSearchLeavesOutAPathThatBecameALink`, `TestRecheckDropsAHolderOnAPathThatBecameALink`, `TestLiveStates`)
- [x] A link marked offline is refused as a link, and nothing below it is asked about (`TestLinkWithOfflineMarkIsReadAsALink` on a fake with a network target, `TestLiveJunctionWithOfflineMarkIsReadAsALink` on a real junction; a live symbolic link to the network needs Developer Mode and is skipped without it: `TestLiveSymlinkToTheNetworkIsRefusedWithoutTouchingIt`)
- [x] Working folders are resolved without opening any path a second time by name (`TestCanonicalFolderOpensNothingByNameAgain`, `TestCanonicalFolderDoesNotOpenANetworkTarget`, `TestLiveWorkingFolder`)
- [ ] A scan of 45,000 files takes no more than 10% longer than before (hands-on)
  Notes, not a tick: a scan of 25,000 small files (500 folders, `lockhound --json`, second run of each pair, 5 pairs, built from main and from this branch, same JSON out) is not slower: second runs 12.09, 6.35, 6.82, 4.5, 3.74 s before (median 6.35) and 6.78, 8.08, 4.63, 4.51, 4.57 s after (median 4.63). An earlier set gave medians 3.68 s and 3.15 s. The noise is larger than any difference, most likely Defender. A reviewer measured `List` alone at 116 to 176 ms on 30,000 files and estimates 3 to 5% overall
