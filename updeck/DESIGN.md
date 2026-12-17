# updeck: design

Status: **draft, awaiting approval**. Shared rules are in [ARCHITECTURE](../docs/ARCHITECTURE.md).

## Brief

**Problem.** Keeping tools current means running `winget upgrade` and `npm outdated -g`, reading two
formats, spotting risky major versions by eye, then typing each upgrade. A program that is running
can also fail to upgrade, as Claude Code did.

**Solution.** One list of everything that can be updated, with risky ones marked. Tick and go.

**Success.** A full update round takes one command, major versions are never installed by accident,
and a program in use is flagged before the upgrade starts instead of failing halfway.

## Scope

**In v1**
- winget packages and global npm packages in one list
- Mark each update as major, minor, patch or unknown
- For npm, offer both the newest version and the newest within the current major version
- Warn when a winget portable program is running
- Upgrade ticked items one at a time, with live output and a clear result for each
- Hide a package or hold it at its current major version
- Plain output: `--json`

**Not in v1**
- Scheduled or unattended updates
- Windows Update, Microsoft Store, pip, cargo, Go tools or VS Code extensions
- Uninstalling or rolling back
- Release notes

## Screen

```
 updeck                                              winget 2   npm 1   checked just now
     PACKAGE        FROM        TO           TYPE       SOURCE
 [x] Git            2.56.1      2.57.0       minor      winget
 [x] Claude Code    2.1.351     2.1.360      patch      winget   running, close it first
>[ ] pnpm           10.34.10    12.29.0      MAJOR      npm      hold at 10 available

 Space tick   v choose version   h hold   i hide   Enter upgrade ticked   r refresh   q quit
```

Nothing is ticked at the start. `A` ticks everything except major, unknown and running items.

## Commands

| Command | Result |
|---|---|
| `updeck` | Open the TUI |
| `updeck --json` | Print available updates |

Upgrades happen only in the TUI in v1, so there is no unattended path to a wrong upgrade.

## Architecture

```
winget source --\
                 >-- same Update type -> holds and hides -> running check -> list
npm source   ---/
ticked items -> queue, one at a time -> run -> check again -> result
```

Each source implements one interface: `List`, and `UpgradeCommand` for an item. Sources load
separately, so npm results show while winget is still working, and one failing does not hide the other.

**winget.** It has no JSON output, and its table is cut to fit the screen and translated by language.
Microsoft's `Microsoft.WinGet.Client` PowerShell module returns real objects, so `updeck` runs `pwsh`
with that module and reads JSON from it. The module is **not installed yet**. If it is missing,
`updeck` shows the install command and still lists npm:

```powershell
Install-Module Microsoft.WinGet.Client -Scope CurrentUser
```

Upgrades run `winget upgrade --id <id> --exact` directly, because that gives readable live output.

**npm.** `npm outdated -g --json`. It exits 1 when updates exist, which is normal, so the JSON decides
success. For a hold, `npm view <name> versions --json` gives the newest version within the major. Its
`wanted` field is not usable for this with global packages. Skip prereleases, and accept a plain string
as well as an array, which is what npm returns when only one version exists. Upgrades run `npm install -g <name>@<exact version>`.

List packages whose installed version winget cannot read too, as `winget upgrade --include-unknown`
does. They show as `unknown`, are never ticked by `A`, and can be hidden.

**Update type.** Compare version numbers where both parse. For `0.x` versions, a minor change counts
as major, because `0.x` gives no stability promise. Anything that cannot be compared is `unknown`.

**Running check.** winget portable programs live in `%LOCALAPPDATA%\Microsoft\WinGet\Packages\<id>_*`.
`updeck` asks `internal/locks` who is using the `.exe` files there. It names the programs and never
closes them. Other installers usually handle this themselves, so they are not checked.

**Upgrading**
- The review screen shows the exact commands before anything runs.
- Items run one at a time, because installers can block each other.
- Some installers show their own admin prompt. `updeck` says this can happen and waits.
- After each item, it checks the installed version again. For winget this check runs once, after the
  last winget item, because each `pwsh` start takes time. Success means the version really changed,
  not only that the command exited 0.
- One failure does not stop the rest. The summary lists each result with the end of its output.

**Settings** are in `%APPDATA%\updeck\config.json`: `hidden` (a list of ids) and `holds` (id to major
version). Battle.net, which winget reports as `Unknown`, is a natural first entry for `hidden`.

## Risks

| Risk | Handling |
|---|---|
| The module's field names differ from expectations | First build task is to capture its real output as a test sample |
| The winget module is not installed | Needs approval to install it before phase 3 starts; a builder never installs it |
| Starting `pwsh` is slow | Load in the background and show npm first |
| Upgrading a tool `updeck` is using, such as `pwsh` or Node | Run those last and say so |
| Package names used in commands | `npm` on Windows is a `.cmd` file, so `cmd.exe` reads its arguments. Check names and versions against a strict allowed pattern first, and pass them as separate arguments |

## Acceptance

- [ ] Lists the same updates as `winget upgrade --include-unknown` and `npm outdated -g` run by hand
- [ ] Still lists npm when the winget module is missing, with the install command shown
- [ ] pnpm 10 to 12 is `MAJOR`, not ticked by `A`, and can be held at 10
- [ ] `0.31` to `0.74` is treated as major
- [ ] Claude Code is flagged as running while a session is open
- [ ] An item that exits 0 without changing version is reported as not upgraded
- [ ] A package name containing `&` or `^` is refused, not run
- [ ] One failed item does not stop the next
- [ ] Tests use fake sources and never install anything
