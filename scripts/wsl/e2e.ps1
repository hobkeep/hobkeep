# End-to-end test of hobkeep wsl install on a real WSL2: import the image,
# check the lockdown from inside and outside the distro, then uninstall and
# check nothing is left. For CI: needs administrator rights and a machine
# with no hobkeep on it.
# Usage: e2e.ps1 -Hobkeep hobkeep.exe -Image hobkeep-wsl-rootfs-amd64.tar.gz
param(
    [Parameter(Mandatory)][string]$Hobkeep,
    [Parameter(Mandatory)][string]$Image
)
# Native commands write progress to stderr; exit codes decide.
$ErrorActionPreference = 'Continue'
$env:WSL_UTF8 = '1'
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

& $Hobkeep wsl install --image $Image
Assert ($LASTEXITCODE -eq 0) 'wsl install'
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

& $Hobkeep wsl install --image $Image
Assert ($LASTEXITCODE -eq 0) 'a second install is a no-op'

& $Hobkeep uninstall --yes
Assert ($LASTEXITCODE -eq 0) 'uninstall'
Assert ((Distros) -notcontains 'hobkeep') 'the distro is gone'
Assert ((Inbound) -eq $before) "the firewall is back to $before"
Assert (-not (Test-Path $env:HOBKEEP_HOME)) 'the hobkeep folder is gone'
Write-Host 'WSL end-to-end: all checks passed'
exit 0
