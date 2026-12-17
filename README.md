# shell_tools

Small terminal tools for PowerShell on Windows 11. Each is one `.exe`, and each does one job.

| Tool | What it does | What it can change |
|---|---|---|
| [`portreaper`](portreaper/README.md) | Shows what is using a port and which project it belongs to | Stops a program, after you confirm |
| [`lockhound`](lockhound/README.md) | Shows which program is holding a file or folder | Stops a program, after you confirm |
| [`pathmedic`](pathmedic/README.md) | Finds broken entries in your PATH and lets you fix them | Your user PATH, after a preview and a backup |
| [`repohop`](repohop/README.md) | Shows the state of every git repo and jumps to one | Nothing in your files. It fetches only when you ask |

A fifth tool, `updeck` (winget and npm updates in one list), is planned and not built yet.

## Before you use them

- **Stopping a program is a hard stop.** It ends at once and cannot save its work. `portreaper` and
  `lockhound` always show which program first, and `portreaper kill --yes` is the only way to skip the question.
- **`pathmedic` writes to the registry** (`HKCU\Environment`, the user PATH only). It makes a backup first, and
  `pathmedic restore ID` puts it back.
- None of them asks for administrator rights, runs in the background, or collects data about you.
- They use the network in two cases only: `repohop` runs `git fetch` when you press `f` or `F`, and `pathmedic`
  looks for the folders in your PATH, which contacts the server if one of them is on a network drive.

## Install

You need 64-bit Windows 11. PowerShell 7 in Windows Terminal is what they are made for.

**Download:** get the `.zip` from the [latest release](https://github.com/DanielTso/shell_tools/releases/latest),
and put the `.exe` files you want in a folder that is on your PATH.

**Or build with Go 1.27 or newer:**

```powershell
go install github.com/DanielTso/shell_tools/portreaper@latest
go install github.com/DanielTso/shell_tools/lockhound@latest
go install github.com/DanielTso/shell_tools/pathmedic@latest
go install github.com/DanielTso/shell_tools/repohop@latest
```

`repohop` also needs git, and [one line in your PowerShell profile](repohop/README.md#set-up-rh) for the `rh`
command.

### Check a download

The files are not signed, so Windows SmartScreen may warn about them. Each release has a `checksums.txt`. Compare
the value it lists with the one this prints:

```powershell
Get-FileHash .\shell_tools_windows_amd64.zip -Algorithm SHA256
```

## Try them safely

These only look, and change nothing:

```powershell
portreaper --json
lockhound --json .
pathmedic --json
repohop --json
```

`repohop --json` creates its settings file, `%APPDATA%\repohop\config.json`, the first time. It looks in `C:\dev`
until you put your own folders there.

## More

- [CHANGELOG](CHANGELOG.md): what changed in each version
- [CONTRIBUTING](CONTRIBUTING.md): report a bug or send a fix
- [SECURITY](SECURITY.md): report a security problem privately
- [ARCHITECTURE](docs/ARCHITECTURE.md): the rules all the tools share. Each tool has its own `DESIGN.md`
- [AGENTS](AGENTS.md): the guide for coding agents, with the build and test commands

## License

[MIT](LICENSE). There is no warranty. Each release lists the licenses of the packages it contains in
`THIRD_PARTY_NOTICES.txt`.
