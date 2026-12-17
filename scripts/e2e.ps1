#requires -Version 7
# Uses the built tools on a dummy project the way a person would, and checks that a neighbour project, its
# server and the rest of the machine come through unharmed. It stops programs and writes the real user PATH,
# so it runs only on a throwaway GitHub machine.
param([Parameter(Mandatory)][string]$Bin)
$ErrorActionPreference = 'Stop'
if ($env:GITHUB_ACTIONS -ne 'true' -or $env:RUNNER_ENVIRONMENT -ne 'github-hosted') {
    throw 'This test stops programs and writes the real PATH. It runs only on a GitHub-hosted machine.'
}
$bin = (Resolve-Path $Bin).Path
$lab = Join-Path $env:RUNNER_TEMP 'shell_tools_lab'
$shop = "$lab\projects\dummy shop é"; $nb = "$lab\projects\neighbour"
$script:fail = 0
function Test-That($name, $ok, $info = '') { if ($ok) { "PASS  $name" } else { $script:fail++; "FAIL  $name   $info" } }
function Get-Print($dir) { Get-ChildItem $dir -Recurse -File -Force | Where-Object Name -ne 'server.log' | Sort-Object FullName | ForEach-Object { $_.FullName + ' ' + (Get-FileHash $_.FullName).Hash + ' ' + $_.LastWriteTimeUtc.Ticks } | Out-String }
function Get-UserPath { $k = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment'); try { "$($k.GetValueKind('Path'))|" + $k.GetValue('Path', '', 'DoNotExpandEnvironmentNames') } finally { $k.Close() } }
function Wait-Port($p) { foreach ($i in 1..50) { try { $c = [Net.Sockets.TcpClient]::new('127.0.0.1', $p); $c.Close(); return $true } catch { Start-Sleep -Milliseconds 100 } } $false }
function Start-Server($dir, $port, $mode) { Start-Process node -ArgumentList 'src/server.js', $port, $mode -WorkingDirectory $dir -PassThru -WindowStyle Hidden }
function Test-Live($p) { -not $p.HasExited }
function Get-OtherValues { $k = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment'); try { ($k.GetValueNames() | Where-Object { $_ -ne 'Path' } | Sort-Object | ForEach-Object { "$_|$($k.GetValueKind($_))|" + $k.GetValue($_, '', 'DoNotExpandEnvironmentNames') }) -join "`n" } finally { $k.Close() } }

# The two projects
foreach ($dir in $shop, $nb) {
    New-Item -ItemType Directory -Force "$dir\src" | Out-Null
    Set-Content "$dir\.gitignore" 'server.log'
    Set-Content "$dir\src\worker.js" 'setTimeout(() => process.exit(0), 20 * 60 * 1000);'
    Set-Content "$dir\src\server.js" @'
const http = require('http'), fs = require('fs'), path = require('path'), { spawn } = require('child_process');
const port = Number(process.argv[2]);
if (process.argv[3] === 'parent') spawn(process.execPath, [path.join(__dirname, 'worker.js')], { stdio: 'ignore' });
const log = fs.openSync(path.join(__dirname, '..', 'server.log'), 'a');
http.createServer((q, r) => r.end('ok')).listen(port, '127.0.0.1', () => fs.writeSync(log, `listening ${port}\n`));
setTimeout(() => process.exit(0), 20 * 60 * 1000);
'@
    git -C $dir init -q -b main
    git -C $dir add -A
    git -C $dir -c user.name=lab -c user.email=lab@example.invalid commit -qm 'chore: start'
    if ($LASTEXITCODE) { throw 'could not make the dummy repo' }
}
Add-Content "$shop\src\server.js" '// edit'; Set-Content "$shop\new.txt" 'new'
New-Item -ItemType Directory -Force "$lab\appdata" | Out-Null

$env:APPDATA = "$lab\appdata"
$pathBefore = Get-UserPath; $shopBefore = Get-Print $shop; $nbBefore = Get-Print $nb
$started = @()
try {
    $a = Start-Server $shop 43111 parent; $b = Start-Server $nb 43112 single; $started += $a, $b
    Test-That 'both dev servers answer' ((Wait-Port 43111) -and (Wait-Port 43112))
    Start-Sleep -Milliseconds 500
    $worker = Get-CimInstance Win32_Process -Filter "ParentProcessId=$($a.Id)" | Where-Object Name -eq 'node.exe'
    Test-That 'the shop server has a child' ($null -ne $worker)

    '--- portreaper'
    $j = & "$bin\portreaper.exe" --json 43111 | ConvertFrom-Json
    Test-That 'names the right process' ($j.Count -eq 1 -and $j[0].pid -eq $a.Id) ($j | ConvertTo-Json -Compress)
    Test-That 'names the folder with a space and é' ($j[0].folder -eq $shop) $j[0].folder
    $out = $null | & "$bin\portreaper.exe" kill 43111 2>&1; $code = $LASTEXITCODE
    Test-That 'a script without --yes is refused (exit 2)' ($code -eq 2 -and (Test-Live $a)) "$code $out"
    $out = 'n' | & "$bin\portreaper.exe" kill 43111 2>&1; $code = $LASTEXITCODE
    Test-That 'piping "n" stops nothing' ($code -ne 0 -and (Test-Live $a)) "$code $out"
    $out = & "$bin\portreaper.exe" kill 43999 --yes 2>&1; $code = $LASTEXITCODE
    Test-That 'a free port stops nothing' ($code -eq 1 -and (Test-Live $a) -and (Test-Live $b)) "$code $out"
    foreach ($bad in 'abc', '0', '-1', '70000', '43111;43112') {
        $out = & "$bin\portreaper.exe" kill $bad --yes 2>&1; $code = $LASTEXITCODE
        Test-That "bad port '$bad' is refused" ($code -eq 2 -and (Test-Live $a) -and (Test-Live $b)) "$code $out"
    }
    $out = & "$bin\portreaper.exe" kill 135 --yes 2>&1; $code = $LASTEXITCODE
    Test-That 'a Windows service port is refused' ($code -ne 0 -and $null -ne (Get-NetTCPConnection -State Listen -LocalPort 135 -ErrorAction SilentlyContinue)) "$code $out"

    '--- lockhound'
    $sw = [Diagnostics.Stopwatch]::StartNew()
    $h = & "$bin\lockhound.exe" --json $shop | ConvertFrom-Json; $code = $LASTEXITCODE
    $mine = @($h.holders | Where-Object pid -eq $a.Id)
    Test-That "finds the open log file ($($sw.ElapsedMilliseconds) ms)" ($code -eq 0 -and $mine.where -contains 'server.log') ($h | ConvertTo-Json -Depth 5 -Compress)
    Test-That 'finds the working folder' ($mine.how -contains 'working folder') ($h | ConvertTo-Json -Depth 5 -Compress)
    Test-That 'does not blame the neighbour' (@($h.holders | Where-Object pid -eq $b.Id).Count -eq 0)
    & "$bin\lockhound.exe" --json "$lab\gone" 2>$null | Out-Null; Test-That 'a missing path exits 1' ($LASTEXITCODE -eq 1) $LASTEXITCODE
    & "$bin\lockhound.exe" --json '\\localhost\c$' 2>$null | Out-Null; Test-That 'a network path exits 2' ($LASTEXITCODE -eq 2) $LASTEXITCODE

    '--- repohop'
    $first = & "$bin\repohop.exe" --json 2>&1; $code = $LASTEXITCODE
    Test-That 'the first run creates its settings in the lab' (Test-Path "$lab\appdata\repohop\config.json") "$code $first"
    @{ roots = @("$lab\projects"); maxDepth = 5; exclude = @('node_modules') } | ConvertTo-Json | Set-Content "$lab\appdata\repohop\config.json"
    $r = & "$bin\repohop.exe" --json | ConvertFrom-Json
    $s = $r | Where-Object path -eq $shop; $n = $r | Where-Object path -eq $nb
    Test-That 'lists both repos' (@($r).Count -eq 2) ($r | ConvertTo-Json -Compress)
    Test-That 'shop: 1 changed, 1 new, needs attention' ($s.changed -eq 1 -and $s.untracked -eq 1 -and $s.needsAttention) ($s | ConvertTo-Json -Compress)
    Test-That 'neighbour: clean' ($n.changed -eq 0 -and $n.untracked -eq 0 -and -not $n.needsAttention) ($n | ConvertTo-Json -Compress)
    $env:Path = "$bin;$env:Path"
    Invoke-Expression (& "$bin\repohop.exe" init pwsh | Out-String)
    Set-Location $lab; rh dummy; Test-That 'rh dummy moves to the shop' ((Get-Location).Path -eq $shop) (Get-Location).Path
    Set-Location $lab; rh no-such-repo 2>$null; Test-That 'rh with no match stays put' ((Get-Location).Path -eq $lab) (Get-Location).Path

    '--- pathmedic (looking only)'
    $p = & "$bin\pathmedic.exe" --json | ConvertFrom-Json; Test-That 'lists PATH' ($LASTEXITCODE -eq 0 -and @($p).Count -gt 5) @($p).Count
    $out = & "$bin\pathmedic.exe" restore 19990101-000000 --yes 2>&1; Test-That 'an unknown backup is refused' ($LASTEXITCODE -eq 1) "$LASTEXITCODE $out"
    $out = & "$bin\pathmedic.exe" restore '..\..\x' --yes 2>&1; Test-That 'a backup name with .. is refused' ($LASTEXITCODE -ne 0) "$LASTEXITCODE $out"
    $out = $null | & "$bin\pathmedic.exe" restore 19990101-000000 2>&1; Test-That 'restore without --yes in a script exits 2' ($LASTEXITCODE -eq 2) "$LASTEXITCODE $out"

    '--- pathmedic writes the real user PATH, and puts it back'
    $others = Get-OtherValues; $backups = [Environment]::GetFolderPath('LocalApplicationData') + '\pathmedic\backups'  # pathmedic asks Windows, not %LOCALAPPDATA%
    $kind, $text = $pathBefore -split '\|', 2
    New-Item -ItemType Directory -Force $backups | Out-Null
    $new = "%USERPROFILE%\e2e-marker;C:\tööls é;$text"
    @{ version = 1; id = '20200101-000000'; created = '2020-01-01T00:00:00Z'; reason = 'e2e'; type = 'REG_EXPAND_SZ'; length = $new.Length; text = $new } |
        ConvertTo-Json | Set-Content "$backups\20200101-000000.json"
    @{ version = 1; id = '20200101-000001'; created = '2020-01-01T00:00:00Z'; reason = 'e2e'; type = 'REG_EXPAND_SZ'; length = 5; text = $new } |
        ConvertTo-Json | Set-Content "$backups\20200101-000001.json"
    $out = & "$bin\pathmedic.exe" restore 20200101-000001 --yes 2>&1
    Test-That 'a damaged backup is refused and PATH is untouched' ($LASTEXITCODE -eq 1 -and "$out" -match 'damaged' -and (Get-UserPath) -ceq $pathBefore) "$LASTEXITCODE $out"
    $out = & "$bin\pathmedic.exe" restore 20200101-000000 --yes 2>&1; $code = $LASTEXITCODE
    Test-That 'a restore writes exactly the backup' ($code -eq 0 -and (Get-UserPath) -ceq "ExpandString|$new") "$code $out"
    $made = @(Get-ChildItem $backups | Where-Object Name -notlike '20200101-*')
    Test-That 'it backed up the old PATH first' ($made.Count -eq 1 -and (Get-Content -Raw $made[0].FullName | ConvertFrom-Json).text -ceq $text) $made.Count
    $out = & "$bin\pathmedic.exe" restore $made[0].BaseName --yes 2>&1; $code = $LASTEXITCODE
    Test-That 'restoring that backup gives the original back exactly' ($code -eq 0 -and (Get-UserPath) -ceq $pathBefore) "$code $out"
    Test-That 'no other value beside PATH changed' ((Get-OtherValues) -ceq $others)

    '--- nothing harmed, then the real stop'
    Test-That 'dummy project files are unchanged' ((Get-Print $shop) -ceq $shopBefore)
    $out = & "$bin\portreaper.exe" kill 43111 --tree --yes 2>&1; $code = $LASTEXITCODE
    Start-Sleep -Milliseconds 300
    Test-That 'kill --tree stops the server and its child' ($code -eq 0 -and $a.HasExited -and -not (Get-Process -Id $worker.ProcessId -ErrorAction SilentlyContinue)) "$code $out"
    Test-That 'the neighbour still runs and answers' ((Test-Live $b) -and (Wait-Port 43112))
    $h = & "$bin\lockhound.exe" --json $shop | ConvertFrom-Json
    Test-That 'the folder is free again' (@($h.holders | Where-Object process -like 'node*').Count -eq 0) ($h | ConvertTo-Json -Depth 5 -Compress)
    Test-That 'neighbour files are unchanged' ((Get-Print $nb) -ceq $nbBefore)
    Test-That 'git agrees both repos are intact' ($(git -C $shop fsck 2>&1 | Out-Null; $LASTEXITCODE) -eq 0 -and $(git -C $nb fsck 2>&1 | Out-Null; $LASTEXITCODE) -eq 0)
    Test-That 'the real user PATH is unchanged' ((Get-UserPath) -ceq $pathBefore)
}
finally { foreach ($x in $started) { if (-not $x.HasExited) { $x.Kill($true) } } }
"`nfailed: $script:fail"
exit ($script:fail -gt 0)
