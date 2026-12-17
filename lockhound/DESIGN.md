# lockhound: design

Status: **approved, built** (2026-12-17). Some hands-on checks are still open. Shared rules are in [ARCHITECTURE](../docs/ARCHITECTURE.md).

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
 PROCESS     PID     HOW              WHERE
>node        21840   working folder   .
 node        21840   file open        .next\trace
 OneDrive    18048   file open        package-lock.json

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
