# Install reelvault.exe from the latest GitHub release after SHA-256 verification.
# Usage: irm https://raw.githubusercontent.com/Taki7980/reelvault/main/install.ps1 | iex
# Env: REELVAULT_VERSION=X.Y.Z (default latest), REELVAULT_INSTALL_DIR (default: folder of the
# reelvault.exe already on PATH, so re-running upgrades it in place; else %USERPROFILE%\.local\bin)
$ErrorActionPreference = 'Stop'
$repo = 'Taki7980/reelvault'

$existing = Get-Command reelvault.exe -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
$installDir = if ($env:REELVAULT_INSTALL_DIR) { $env:REELVAULT_INSTALL_DIR }
    elseif ($existing) { Split-Path $existing.Source }
    else { Join-Path $env:USERPROFILE '.local\bin' }

if ($env:REELVAULT_VERSION) {
    $version = $env:REELVAULT_VERSION.TrimStart('v')
} else {
    $version = (Invoke-RestMethod "https://api.github.com/repos/$repo/releases/latest").tag_name.TrimStart('v')
}
if ($version -notmatch '^\d+\.\d+\.\d+$') {
    throw "Unable to resolve a stable release version (got: $version)"
}

$arch = switch ($env:PROCESSOR_ARCHITECTURE) {
    'AMD64' { 'amd64' }
    'ARM64' { 'arm64' }
    default { throw "Unsupported architecture: $env:PROCESSOR_ARCHITECTURE" }
}
$asset = "reelvault-v$version-windows-$arch.exe"
$base = "https://github.com/$repo/releases/download/v$version"

$tmp = Join-Path ([IO.Path]::GetTempPath()) ([Guid]::NewGuid())
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
    Invoke-WebRequest "$base/SHA256SUMS" -OutFile (Join-Path $tmp 'SHA256SUMS') -UseBasicParsing
    Invoke-WebRequest "$base/$asset" -OutFile (Join-Path $tmp $asset) -UseBasicParsing

    $line = Get-Content (Join-Path $tmp 'SHA256SUMS') | Where-Object { ($_ -split '\s+\*?')[1] -eq $asset } | Select-Object -First 1
    if (-not $line) { throw "No SHA-256 checksum listed for $asset" }
    $expected = ($line -split '\s+')[0].ToLowerInvariant()
    $actual = (Get-FileHash (Join-Path $tmp $asset) -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($expected -ne $actual) { throw "SHA-256 verification failed for $asset" }

    New-Item -ItemType Directory -Force -Path $installDir | Out-Null
    $target = Join-Path $installDir 'reelvault.exe'
    # A running exe cannot be overwritten on Windows, but it can be renamed.
    if (Test-Path $target) {
        Get-ChildItem $installDir -Filter 'reelvault.exe.old*' | Remove-Item -Force -ErrorAction SilentlyContinue
        $old = 'reelvault.exe.old'
        if (Test-Path "$target.old") { $old = "reelvault.exe.old-$([DateTime]::UtcNow.Ticks)" }
        Rename-Item $target $old
    }
    Move-Item -Force (Join-Path $tmp $asset) $target
} finally {
    Remove-Item -Recurse -Force $tmp
}

$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
if (($userPath -split ';') -notcontains $installDir -and ($env:Path -split ';') -notcontains $installDir) {
    $newPath = if ($userPath) { "$userPath;$installDir" } else { $installDir }
    [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
    Write-Host "Added $installDir to your user PATH (restart your terminal if needed)."
}

Write-Host "Installed reelvault $version to $installDir\reelvault.exe (SHA-256 verified)"
Write-Host "Run: reelvault        (launch interactive Vault TUI)"
Write-Host "     reelvault update (upgrade to the latest GitHub release)"
