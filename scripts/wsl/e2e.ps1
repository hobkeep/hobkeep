# End-to-end test of hobkeep wsl install on a real WSL2: import the image,
# check the lockdown from inside and outside the distro, then uninstall and
# check nothing is left. For CI: needs administrator rights and a machine
# with no hobkeep on it.
# Then the stack: hobkeep up from Windows, a real answer on Windows'
# localhost, hobkeep down and up again.
# Usage: e2e.ps1 -Hobkeep hobkeep.exe -Image hobkeep-wsl-rootfs-amd64.tar.gz -LinuxBinary hobkeep-linux-amd64
param(
    [Parameter(Mandatory)][string]$Hobkeep,
    [Parameter(Mandatory)][string]$Image,
    [Parameter(Mandatory)][string]$LinuxBinary,
    [int]$ColdStarts = 5
)
# Native commands write progress to stderr; exit codes decide.
$ErrorActionPreference = 'Continue'
$env:WSL_UTF8 = '1'
$env:HOBKEEP_DEBUG = '1'  # show the distro's state if up has to restart it
$env:HOBKEEP_HOME = Join-Path $env:LOCALAPPDATA 'hobkeep-e2e'
$vm = '{40E0AC32-46A5-438A-A0B2-2B479E8F2E90}'

function Assert($ok, $what) {
    if (-not $ok) { Write-Host "FAIL: $what"; exit 1 }
    Write-Host "ok: $what"
}
function Distros { @(wsl --list --quiet | ForEach-Object { $_.Trim() } | Where-Object { $_ }) }
function Inbound { (Get-NetFirewallHyperVVMSetting -PolicyStore PersistentStore -Name $vm).DefaultInboundAction.ToString() }
# The command is one argument, so nothing is re-split on the way.
function Inside($cmd) { (wsl -d hobkeep -u root --exec /bin/sh -c $cmd) -join "`n" }

Assert ((Distros) -notcontains 'hobkeep') 'no hobkeep distro before the test'
$before = Inbound

& $Hobkeep wsl install --image $Image --linux-binary $LinuxBinary
$code = $LASTEXITCODE  # Inside overwrites it
if ($code) { Inside 'systemctl --failed --no-pager; journalctl -b --no-pager -n 80' }
Assert ($code -eq 0) 'wsl install'
Assert ((Distros) -contains 'hobkeep') 'the distro is registered'
Assert ((Inbound) -eq 'Block') 'inbound to the WSL VM is blocked'

Assert ((Inside 'cat /etc/debian_version') -match '^13') 'Debian 13 boots'
Assert ((Inside 'uname -r') -match 'WSL2') 'it runs under WSL2'
# systemd takes a moment after the first start.
$state = Inside 'timeout 90 systemctl is-system-running --wait'
Assert ($state -match 'running|degraded') "systemd is up ($state)"
Assert ((Inside 'ls -A /mnt/c 2>/dev/null | head -1') -eq '') 'no Windows drive inside the distro'
Assert ((Inside 'grep -c drvfs /proc/mounts') -eq '0') 'no drvfs mount'
if ($state -match 'degraded') { Inside 'systemctl --failed --no-legend --plain' }
# Interop: try it for real. Put a Windows program inside the distro, as a
# compromised process could, and start it every way there is.
cmd /c "wsl -d hobkeep -u root --exec /bin/sh -c ""cat > /root/cmd.exe; chmod +x /root/cmd.exe"" < %SystemRoot%\System32\cmd.exe"
Assert ((Inside 'head -c 2 /root/cmd.exe') -eq 'MZ') 'a Windows program was copied in'
Write-Host (Inside 'ls -l /proc/sys/fs/binfmt_misc /run/WSL 2>&1; cat /proc/sys/fs/binfmt_misc/WSLInterop* 2>&1')
$try = Inside 'cd /root; ./cmd.exe /c echo ESC""APED 2>&1; /init /root/cmd.exe /root/cmd.exe /c echo ESC""APED 2>&1; for s in /run/WSL/*; do WSL_INTEROP=$s ./cmd.exe /c echo ESC""APED 2>&1; done'
Write-Host "interop attempts: $try"
Assert ($try -notmatch 'ESCAPED') 'Windows programs cannot be started from the distro'
Assert ((Inside 'echo $PATH') -notmatch '(?i)windows') 'no Windows PATH'
Assert ((Inside 'systemctl is-enabled docker.service docker.socket containerd.service | sort -u') -eq 'masked') 'rootful Docker is masked'

$doctor = (& $Hobkeep doctor --skip-egress --json) -join "`n" | ConvertFrom-Json
foreach ($id in 'wsl-distro', 'hyperv-firewall') {
    $r = $doctor.results | Where-Object { $_.id -eq $id }
    Assert ($r.status -eq 'pass') "doctor: $id ($($r.detail))"
}

$again = (& $Hobkeep wsl install --image $Image --linux-binary $LinuxBinary) -join "`n"
Assert ($LASTEXITCODE -eq 0 -and $again -match 'up to date') 'a second install is a no-op'

# The stack, driven from Windows.
# Each command has a limit: a distro that did not boot properly hangs some.
function Diagnose {
    foreach ($c in 'cat /proc/1/comm', 'ps -eo pid,user,stat,wchan:20,etime,args', 'ls -la /run/hobkeep /run/user /run/systemd',
        'systemctl is-system-running', 'systemctl list-jobs --no-pager', 'systemctl --failed --no-pager',
        'systemctl status hobkeep-engine "user@*" --no-pager -n 30', 'journalctl -b --no-pager -n 150', 'dmesg | tail -n 60', 'free -m; df -h /') {
        Write-Host "--- $c"
        wsl -d hobkeep -u root --exec /usr/bin/timeout -k 2 15 /bin/sh -c $c 2>&1 | ForEach-Object { Write-Host $_ }
    }
}
$port = 7000
$up = (& $Hobkeep up --port $port) -join "`n"
$code = $LASTEXITCODE
if ($code) { Diagnose }
Assert ($code -eq 0) 'hobkeep up'
Assert ($up -match 'Password:') 'up printed the admin password once'
& $Hobkeep models pull stories15m-q4_0
Assert ($LASTEXITCODE -eq 0) 'models pull'
& $Hobkeep up --port $port
Assert ($LASTEXITCODE -eq 0) 'up again with a model'
$key = @(& $Hobkeep keys create --label ci --models stories15M-q4_0)[0].Trim()
Assert ($key -like 'hobkeep_*') 'keys create'
Start-Sleep 2

function Chat($key) {
    $req = @{
        Uri = "http://127.0.0.1:$port/v1/chat/completions"; Method = 'Post'; TimeoutSec = 300
        Headers = @{ Host = "api.hobkeep.localhost:$port"; Authorization = "Bearer $key" }
        ContentType = 'application/json'; SkipHttpErrorCheck = $true
        Body = '{"model":"stories15M-q4_0","messages":[{"role":"user","content":"Once upon a time"}],"max_tokens":16}'
    }
    Invoke-WebRequest @req
}
$r = Chat $key
Assert ($r.StatusCode -eq 200 -and $r.Content -match '"choices"') 'a chat completion from Windows on 127.0.0.1'
Assert ((Chat 'hobkeep_000000000000_wrong').StatusCode -eq 401) 'a wrong key is refused'
# Nothing listens beyond loopback on the Windows side.
$listen = @(Get-NetTCPConnection -State Listen -LocalPort $port -ErrorAction SilentlyContinue | ForEach-Object LocalAddress | Sort-Object -Unique)
Write-Host "Windows listens on port ${port}: $listen"
Assert ($listen.Count -gt 0 -and -not ($listen | Where-Object { $_ -notin '127.0.0.1', '::1' })) 'the port is on loopback only'

# WSL stops an idle distro after seconds; the stack has to outlive that.
Start-Sleep 90
Assert ((wsl --list --running --quiet) -contains 'hobkeep') 'the distro is still running after 90 idle seconds'
Assert ((Chat $key).StatusCode -eq 200) 'the stack still answers'

$doctor = (& $Hobkeep doctor --json) -join "`n" | ConvertFrom-Json
foreach ($r in $doctor.results) { Write-Host "doctor $($r.id): $($r.status) $($r.detail)" }
foreach ($id in 'containers', 'ports', 'telemetry', 'networks', 'egress') {
    Assert (($doctor.results | Where-Object id -eq "distro-$id").status -eq 'pass') "doctor inside the distro: $id"
}

# Several times: a boot that fails one time in a few is still broken.
foreach ($i in 1..$ColdStarts) {
    & $Hobkeep down
    Assert ($LASTEXITCODE -eq 0) "hobkeep down ($i)"
    Start-Sleep 5
    Assert ((wsl --list --running --quiet) -notcontains 'hobkeep') 'down stops the distro'
    $t = Get-Date
    & $Hobkeep up --port $port
    $code = $LASTEXITCODE
    Write-Host "cold start $i took $([int]((Get-Date) - $t).TotalSeconds)s"
    if ($code) { Diagnose }
    Assert ($code -eq 0) "up after a cold start ($i)"
    Assert ((Chat $key).StatusCode -eq 200) 'it answers after a cold start'
}

# Models on a Windows drive: refused while there are models, then used for
# the download and the answer, after a cold start too.
$drive = Join-Path $env:RUNNER_TEMP 'hobkeep models'
& $Hobkeep storage set-models-dir $drive
Assert ($LASTEXITCODE -ne 0) 'another models folder is refused while there are models'
Inside 'rm -f /var/lib/hobkeep/data/models/*.gguf'
& $Hobkeep storage set-models-dir $drive
$code = $LASTEXITCODE
if ($code) { Diagnose }
Assert ($code -eq 0) 'storage set-models-dir on a Windows drive'
Inside 'cat /etc/fstab; grep windows-models /proc/mounts; ls -la /var/lib/hobkeep/windows-models'
& $Hobkeep storage
& $Hobkeep models pull stories15m-q4_0
Assert ($LASTEXITCODE -eq 0) 'models pull to the Windows drive'
$file = Join-Path $drive 'models\stories15M-q4_0.gguf'
Assert ((Get-FileHash $file).Hash -eq '66967FBECE6DBE97886593FDBB73589584927E29119EC31F08090732D1861739') 'the model is on the Windows drive, intact'
foreach ($i in 1..2) {
    & $Hobkeep up --port $port
    $code = $LASTEXITCODE
    if ($code) { Diagnose }
    Assert ($code -eq 0) "up with models on the Windows drive ($i)"
    Assert ((Chat $key).StatusCode -eq 200) 'it answers from a model on the Windows drive'
    & $Hobkeep down
    Assert ($LASTEXITCODE -eq 0) 'down'
}
Assert (-not (Inside 'ls /mnt/c 2>/dev/null')) 'no other Windows folder is visible'


# Game mode follows a pretend game, through the hidden watcher.
& $Hobkeep up --port $port
Assert ($LASTEXITCODE -eq 0) 'up for game mode'
& $Hobkeep game add hobkeep-pretend-game.exe
Assert ($LASTEXITCODE -eq 0) 'game add'
function GameMode([bool]$want, [int]$seconds) {
    foreach ($i in 1..$seconds) {
        if ((& $Hobkeep game status --json | ConvertFrom-Json).paused -eq $want) { return $true }
        Start-Sleep 1
    }
    return $false
}
$pretend = Join-Path $env:RUNNER_TEMP 'hobkeep-pretend-game.exe'
Copy-Item "$env:SystemRoot\System32\PING.EXE" $pretend
Assert (-not (& $Hobkeep game status --json | ConvertFrom-Json).paused) 'game mode is off before the game'
$proc = Start-Process $pretend -ArgumentList '-n', '600', '127.0.0.1' -PassThru -WindowStyle Hidden
Assert (GameMode $true 90) 'game mode starts with the game'
& $Hobkeep game status
Assert ((Chat $key).StatusCode -eq 503) 'requests are refused during the game'
Stop-Process -Id $proc.Id -Force
Assert (GameMode $false 90) 'game mode ends with the game'
Assert ((Chat $key).StatusCode -eq 200) 'it answers after the game'
& $Hobkeep down
Assert ($LASTEXITCODE -eq 0) 'down after game mode'

& $Hobkeep nonsense 2>$null
Assert ($LASTEXITCODE -ne 0) 'a bad command fails'

& $Hobkeep uninstall --yes
Assert ($LASTEXITCODE -eq 0) 'uninstall'
Assert ((Distros) -notcontains 'hobkeep') 'the distro is gone'
Assert ((Inbound) -eq $before) "the firewall is back to $before"
Assert (-not (Test-Path $env:HOBKEEP_HOME)) 'the hobkeep folder is gone'
Assert (Test-Path $file) 'models on another drive are kept without a yes'
Remove-Item -Recurse -Force $drive
Write-Host 'WSL end-to-end: all checks passed'
exit 0
