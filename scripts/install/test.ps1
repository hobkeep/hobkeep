# Tests install.ps1 against a local stand-in for a release. Functions named
# Invoke-WebRequest and Invoke-RestMethod shadow the cmdlets, so the script
# under test runs unmodified. Meant for CI: it edits the user PATH and puts
# it back.
# Usage: test.ps1 DIST (a folder holding this host's hobkeep-windows-ARCH.exe)
param([Parameter(Mandatory)][string]$Dist)
$ErrorActionPreference = 'Stop'
$script = Join-Path $PSScriptRoot 'install.ps1'
$work = Join-Path ([IO.Path]::GetTempPath()) ('hobkeep-test-' + [Guid]::NewGuid())
$global:FakeRelease = Join-Path $work 'release'
$signed = Join-Path $work 'signed'
New-Item -ItemType Directory -Path $global:FakeRelease, $signed | Out-Null
Copy-Item (Join-Path $Dist 'hobkeep-windows-*.exe') $global:FakeRelease
$sums = Join-Path $global:FakeRelease 'SHA256SUMS'
Get-ChildItem $global:FakeRelease -Filter *.exe | ForEach-Object {
    (Get-FileHash -Algorithm SHA256 $_.FullName).Hash.ToLowerInvariant() + '  ' + $_.Name
} | Set-Content -Encoding Ascii $sums
Set-Content (Join-Path $global:FakeRelease 'SHA256SUMS.sigstore.json') 'bundle'
# Like the real cosign, the fake writes to stderr even on success.
Set-Content -Encoding Ascii (Join-Path $signed 'cosign.cmd') "@echo off`r`necho fake cosign 1>&2`r`nexit /b %FAKE_COSIGN_EXIT%"

function global:Invoke-WebRequest {
    param([switch]$UseBasicParsing, [string]$Uri, [string]$OutFile)
    $base = 'https://github.com/hobkeep/hobkeep/releases/download/v0.0.1/'
    if (-not $Uri.StartsWith($base)) { throw "unexpected URL $Uri" }
    Copy-Item (Join-Path $global:FakeRelease $Uri.Substring($base.Length)) $OutFile
}
function global:Invoke-RestMethod {
    param([switch]$UseBasicParsing, [string]$Uri)
    if ($Uri -ne 'https://api.github.com/repos/hobkeep/hobkeep/releases/latest') { throw "unexpected URL $Uri" }
    [pscustomobject]@{ tag_name = 'v0.0.1' }
}
function Assert($ok, $what) { if (-not $ok) { throw "FAIL: $what" } }
function Assert-Refused($want, $params) {
    $dir = Join-Path $work ([Guid]::NewGuid())
    $msg = ''
    try { & $script -Dir $dir @params } catch { $msg = "$_" }
    Assert ($msg -like "*$want*") "want '$want', got '$msg'"
    Assert (-not (Test-Path (Join-Path $dir 'hobkeep.exe'))) "refused ($want) but left a binary"
}

$oldPath, $oldLocal = $env:Path, $env:LOCALAPPDATA
$key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
$raw = { $key.GetValue('Path', $null, 'DoNotExpandEnvironmentNames') }
$oldUser = & $raw
try {
    $key.SetValue('Path', '%USERPROFILE%\keep', 'ExpandString')

    # The documented one-liner: piped to iex, default folder.
    $env:LOCALAPPDATA = Join-Path $work 'local'
    # In its own scope, as iex writes the script's variables to the caller's.
    & { Get-Content -Raw $script | Invoke-Expression }
    $dir = Join-Path $env:LOCALAPPDATA 'hobkeep\bin'
    Assert ((& (Join-Path $dir 'hobkeep.exe') version) -match 'v0\.0\.1') 'installed binary does not run'
    Assert ((& $raw) -eq "%USERPROFILE%\keep;$dir") "user PATH is $(& $raw)"
    & $script # again: replaces the binary, adds nothing to PATH
    Assert ((& $raw) -eq "%USERPROFILE%\keep;$dir") "PATH after a second run is $(& $raw)"

    $key.DeleteValue('Path')
    & $script
    Assert ((& $raw) -eq $dir) "PATH from none is $(& $raw)"

    Assert-Refused 'RequireSignature' @{ RequireSignature = $true }
    Assert-Refused 'bad version' @{ Version = 'latest' }
    $env:Path = "$signed;$oldPath"
    $env:FAKE_COSIGN_EXIT = '0'
    & $script -RequireSignature -Dir (Join-Path $work 'signed-out')
    Assert (Test-Path (Join-Path $work 'signed-out\hobkeep.exe')) 'signed install'
    $env:FAKE_COSIGN_EXIT = '1'
    Assert-Refused 'does not verify' @{}
    $env:Path = $oldPath

    Get-ChildItem $global:FakeRelease -Filter *.exe | ForEach-Object { Add-Content $_.FullName 'x' }
    Assert-Refused 'checksum mismatch' @{}
    Set-Content $sums ''
    Assert-Refused 'not in SHA256SUMS' @{}
} finally {
    $env:Path, $env:LOCALAPPDATA = $oldPath, $oldLocal
    if ($null -eq $oldUser) { $key.DeleteValue('Path', $false) } else { $key.SetValue('Path', $oldUser, 'ExpandString') }
    $key.Close()
    Remove-Item -Recurse -Force $work -ErrorAction SilentlyContinue
}
Write-Host "install.ps1: all tests passed on PowerShell $($PSVersionTable.PSVersion)"
exit 0 # not the fake cosign's last exit code
