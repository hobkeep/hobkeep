# Installs hobkeep.exe on Windows, for the current user, without admin.
#
#   irm https://raw.githubusercontent.com/hobkeep/hobkeep/main/scripts/install/install.ps1 | iex
#   .\install.ps1 [-Version vX.Y.Z] [-Dir $env:LOCALAPPDATA\hobkeep\bin] [-RequireSignature]
#
# Before anything is installed: the exe's SHA-256 must match SHA256SUMS from
# the same release, and, if cosign is on PATH, SHA256SUMS must carry a valid
# keyless signature from this repository's release workflow for that tag.
# Without cosign the trust root is HTTPS to github.com; the script says so.
[CmdletBinding()]
param(
    [string]$Version = '',
    [string]$Dir = (Join-Path $env:LOCALAPPDATA 'hobkeep\bin'),
    [switch]$RequireSignature
)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
# Windows PowerShell 5.1 may default to TLS 1.0; GitHub needs 1.2.
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

$repo = 'hobkeep/hobkeep'
# A 32-bit PowerShell on 64-bit Windows reports x86; the real one is in
# PROCESSOR_ARCHITEW6432.
$cpu = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
switch ($cpu) {
    'AMD64' { $arch = 'amd64' }
    'ARM64' { $arch = 'arm64' }
    default { throw "unsupported CPU: $cpu" }
}

if (-not $Version) {
    # The latest published (not draft, not pre-release) release.
    $Version = (Invoke-RestMethod -UseBasicParsing -Uri "https://api.github.com/repos/$repo/releases/latest").tag_name
}
if ($Version -notmatch '^v\d+\.\d+\.\d+') { throw "bad version '$Version'" }

$tmp = Join-Path ([IO.Path]::GetTempPath()) ("hobkeep-" + [Guid]::NewGuid())
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
    $base = "https://github.com/$repo/releases/download/$Version"
    $asset = "hobkeep-windows-$arch.exe"
    function Get-Asset($name) { Invoke-WebRequest -UseBasicParsing -Uri "$base/$name" -OutFile (Join-Path $tmp $name) }

    Write-Host "Downloading hobkeep $Version for windows/$arch"
    Get-Asset $asset
    Get-Asset 'SHA256SUMS'
    $sums = Join-Path $tmp 'SHA256SUMS'

    if (Get-Command cosign -ErrorAction SilentlyContinue) {
        Get-Asset 'SHA256SUMS.sigstore.json'
        # cosign reports success on stderr, which Windows PowerShell 5.1
        # turns into a terminating error under 'Stop'. The exit code decides.
        $ErrorActionPreference = 'Continue'
        & cosign verify-blob --bundle (Join-Path $tmp 'SHA256SUMS.sigstore.json') `
            --certificate-identity "https://github.com/$repo/.github/workflows/release.yml@refs/tags/$Version" `
            --certificate-oidc-issuer 'https://token.actions.githubusercontent.com' $sums 2>$null | Out-Null
        $verified = $LASTEXITCODE -eq 0
        $ErrorActionPreference = 'Stop'
        if (-not $verified) { throw 'SHA256SUMS signature does not verify; nothing installed' }
        Write-Host "Signature verified: built by $repo's release workflow for $Version"
    } elseif ($RequireSignature) {
        throw 'cosign is not installed and -RequireSignature was given; nothing installed'
    } else {
        Write-Host 'cosign not found: checking the checksum only (trusting HTTPS to github.com).'
        Write-Host 'For a signature check, install cosign and run this again.'
    }

    $want = $null
    foreach ($line in Get-Content $sums) {
        $f = $line -split '\s+', 2
        if ($f.Count -eq 2 -and $f[1].TrimStart('*') -eq $asset) { $want = $f[0].ToLowerInvariant() }
    }
    if (-not $want) { throw "$asset is not in SHA256SUMS" }
    $got = (Get-FileHash -Algorithm SHA256 (Join-Path $tmp $asset)).Hash.ToLowerInvariant()
    if ($got -ne $want) { throw "checksum mismatch for $asset; nothing installed" }
    Write-Host 'Checksum verified'

    New-Item -ItemType Directory -Force -Path $Dir | Out-Null
    Move-Item -Force (Join-Path $tmp $asset) (Join-Path $Dir 'hobkeep.exe')
    Write-Host "Installed $(Join-Path $Dir 'hobkeep.exe')"

    # Edit the raw registry value, so entries such as %USERPROFILE%\bin stay
    # unexpanded.
    $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
    try {
        $userPath = [string]$key.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
        if (($userPath -split ';') -notcontains $Dir) {
            $newPath = (@($userPath.TrimEnd(';'), $Dir) | Where-Object { $_ }) -join ';'
            $key.SetValue('Path', $newPath, [Microsoft.Win32.RegistryValueKind]::ExpandString)
            # Setting any variable through .NET tells running programs that
            # the environment changed; this one is removed again at once.
            [Environment]::SetEnvironmentVariable('HOBKEEP_INSTALL_TMP', '1', 'User')
            [Environment]::SetEnvironmentVariable('HOBKEEP_INSTALL_TMP', $null, 'User')
            Write-Host "Added $Dir to your user PATH (open a new terminal)."
        }
    } finally {
        $key.Close()
    }
    Write-Host 'Next: hobkeep hardware, then hobkeep wsl install'
} finally {
    Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}
