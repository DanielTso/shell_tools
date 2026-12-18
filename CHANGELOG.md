# Changelog

Changes that matter to people who use the tools. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/spec/v2.0.0.html). All tools share one version number.

## [Unreleased]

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
