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

### Known limits

- The `.exe` files are not signed, so Windows SmartScreen may warn about them.
- `lockhound` cannot see a program that holds only a folder handle, such as a file watcher, and never checks
  online-only OneDrive files.
- `repohop` does not fetch repos that are submodules.
