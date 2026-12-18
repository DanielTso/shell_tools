# Changelog

Changes that matter to people who use the tools. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/spec/v2.0.0.html). All tools share one version number.

## [Unreleased]

## [0.1.0] - 2026-12-18

### Added

- `portreaper`: see what is listening on a TCP port and which project folder it belongs to, and stop it after a
  confirmation, alone or with its children.
- `lockhound`: see which program has a file open, or is running inside a folder, and stop it after a confirmation.
- `pathmedic`: see missing, blank and duplicate PATH entries, and edit the user PATH with a preview, a backup and
  a restore command.
- `repohop`: see the branch, changes, sync state and last commit of every git repo, jump to one with `rh`, and
  fetch on request.
- `--json`, `--version` and `--help` in every tool.

### Security

- `repohop`: no program can start while repos are read. Reading runs git in a one-process job, and everything git
  could be sent to (the `.git` file, `commondir`, alternates, settings files, the index, nested `.git` files,
  links) is checked in Go first, through opens that do not follow links. A repo can no longer make `repohop`, or
  the git it runs, open a network path or read refs from another place while repos are listed. A fetch from a
  local folder is refused.
- `portreaper` and `lockhound` no longer crash, or write one byte past a buffer, when another program sets an
  odd length for its own working folder.
- `portreaper`: a program name with a hidden-text control character can no longer hide the real PID and port in the
  stop confirmation.
- `lockhound`: the "Check with" command it prints now quotes every kind of single quote that PowerShell accepts, so a
  folder name with a curly quote cannot add commands.
- A very long run of combining characters in a name, branch or path can no longer freeze the screen while it is
  drawn.
- `lockhound`: a folder swapped for a link during a scan is no longer entered or asked about, and a link that
  also carries the offline mark is read as a link.

### Changed

- `repohop` shows a repo it cannot check safely as `not checked`, with the reason, and a `*` after CHANGES when
  new files were not counted. A repo whose own settings include something that is not known to be harmless, an
  `[include]`, a link inside `.git`, or a path that is not a plain local path is no longer read. `--json` has
  four new fields: `notChecked`, `reason`, `newFilesCounted` and `note`.
- `repohop`: a fetch from a local folder, a `file:` address or a remote with an odd name is refused. Fetch those
  by hand. While a fetch runs, the repo's settings files are held, so another git command that writes settings
  there fails until it ends.
- `portreaper` and `lockhound`: the stop confirmation and the messages after it now lead with the PID and port,
  for example `Stop PID 10 on port 3000: node?`, and the program's name comes last, so a long or odd name cannot
  push them off the screen.
- `portreaper` and `lockhound`: the PID column now comes before the process name, and the lists printed by
  `portreaper kill` give the PID first with a shortened name, so an odd name cannot disturb the numbers.

### Fixed

- `lockhound` gives the right answer for a file or folder whose name ends in a dot or a space. It used to ask
  about the name without the dot, and could show "nothing found" for a file that was held.
  A path typed in full with a trailing dot is no longer turned into the name without it.

### Known limits

- The `.exe` files are not signed, so Windows SmartScreen may warn about them.
- `lockhound` cannot see a program that holds only a folder handle, such as a file watcher, and never checks
  online-only OneDrive files.
- `repohop` does not fetch repos that are submodules.
