#requires -Version 7
# Builds the release files. -Package also makes the zip and checksums.txt.
param(
    [Parameter(Mandatory)][ValidatePattern('^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$')][string]$Version,
    [string]$Out = 'dist',
    [switch]$Package
)
$ErrorActionPreference = 'Stop'
$root = Split-Path $PSScriptRoot
$dest = [IO.Path]::GetFullPath($Out, $PWD.Path)
if ((Test-Path $dest) -and (Get-ChildItem $dest -Force)) { throw "$dest is not empty. Nothing was built." }
New-Item -ItemType Directory -Force $dest | Out-Null

$env:GOOS = 'windows'; $env:GOARCH = 'amd64'; $env:CGO_ENABLED = '0'
$flags = "-s -w -X github.com/DanielTso/shell_tools/internal/cli.stamp=$Version"
foreach ($tool in 'portreaper', 'lockhound', 'pathmedic', 'repohop') {
    $exe = Join-Path $dest "$tool.exe"
    go build -C $root -trimpath -ldflags $flags -o $exe "./$tool"
    if ($LASTEXITCODE) { throw "building $tool failed" }
    $said = & $exe --version
    if ($said -ne "$tool $Version") { throw "$tool --version printed '$said', expected '$tool $Version'" }
    $said
}
if ($Package) {
    $zip = Join-Path $dest 'shell_tools_windows_amd64.zip'
    Compress-Archive -Path (Join-Path $dest '*.exe'), (Join-Path $root 'LICENSE'), (Join-Path $root 'README.md'), (Join-Path $root 'CHANGELOG.md') -DestinationPath $zip
    Get-ChildItem $dest -File | Where-Object Name -ne 'checksums.txt' | Sort-Object Name |
        ForEach-Object { (Get-FileHash $_.FullName -Algorithm SHA256).Hash.ToLower() + '  ' + $_.Name } |
        Set-Content (Join-Path $dest 'checksums.txt')
    Get-Content (Join-Path $dest 'checksums.txt')
}
