[CmdletBinding()]
param(
    [switch]$WithBrowserCookies,
    [string]$Ref = $(if ($env:REELVAULT_REF) { $env:REELVAULT_REF } else { "main" })
)

$ErrorActionPreference = "Stop"

if (-not $WithBrowserCookies -and $env:REELVAULT_WITH_BROWSER_COOKIES -eq "1") {
    $WithBrowserCookies = $true
}

$RepoUrl = "https://github.com/Taki7980/reelvault.git"
$ArchiveUrl = "https://github.com/Taki7980/reelvault/archive/$Ref.zip"
$GitSpec = "git+$RepoUrl@$Ref"
$HasGit = $null -ne (Get-Command git -ErrorAction SilentlyContinue)
if ($WithBrowserCookies) {
    $UvPipxSpec = "reelvault[browser-cookies] @ $GitSpec"
    $ArchiveSpec = "reelvault[browser-cookies] @ $ArchiveUrl"
} else {
    $UvPipxSpec = $GitSpec
    $ArchiveSpec = $ArchiveUrl
}
$InstallSpec = if ($HasGit) { $UvPipxSpec } else { $ArchiveSpec }

function Write-Step([string]$Msg) {
    Write-Host "==> $Msg" -ForegroundColor Cyan
}

function Test-Python311([string]$Exe, [string[]]$PrefixArgs = @()) {
    try {
        & $Exe @PrefixArgs -c "import sys; raise SystemExit(0 if sys.version_info >= (3, 11) else 1)" 2>$null | Out-Null
        return ($LASTEXITCODE -eq 0)
    } catch {
        return $false
    }
}

function Find-Python311 {
    $candidates = @(
        @{ Exe = "py"; Args = @("-3.14") },
        @{ Exe = "py"; Args = @("-3.13") },
        @{ Exe = "py"; Args = @("-3.12") },
        @{ Exe = "py"; Args = @("-3.11") },
        @{ Exe = "py"; Args = @("-3") },
        @{ Exe = "python"; Args = @() },
        @{ Exe = "python3"; Args = @() }
    )
    foreach ($cand in $candidates) {
        $cmd = Get-Command $cand.Exe -ErrorAction SilentlyContinue
        if ($null -ne $cmd -and (Test-Python311 $cmd.Source $cand.Args)) {
            return @{ Exe = $cmd.Source; Args = $cand.Args }
        }
    }
    return $null
}

function Ensure-UserPathEntry([string]$DirPath) {
    $currentUserPath = [Environment]::GetEnvironmentVariable("Path", "User")
    $parts = @()
    if ($currentUserPath) {
        $parts = $currentUserPath.Split(";", [System.StringSplitOptions]::RemoveEmptyEntries)
    }
    $normalizedTarget = $DirPath.TrimEnd("\")
    $already = $false
    foreach ($p in $parts) {
        if ($p.TrimEnd("\").Equals($normalizedTarget, [System.StringComparison]::OrdinalIgnoreCase)) {
            $already = $true
            break
        }
    }
    if (-not $already) {
        $newUserPath = if ($parts.Count -gt 0) { "$currentUserPath;$DirPath" } else { $DirPath }
        [Environment]::SetEnvironmentVariable("Path", $newUserPath, "User")
        Write-Host "Added $DirPath to User PATH." -ForegroundColor DarkGray
    }
    $sessionParts = $env:Path.Split(";", [System.StringSplitOptions]::RemoveEmptyEntries)
    $inSession = $false
    foreach ($p in $sessionParts) {
        if ($p.TrimEnd("\").Equals($normalizedTarget, [System.StringComparison]::OrdinalIgnoreCase)) {
            $inSession = $true
            break
        }
    }
    if (-not $inSession) {
        $env:Path = "$DirPath;$env:Path"
    }
}

$InstallMethod = ""
$UvCmd = Get-Command uv -ErrorAction SilentlyContinue
$PipxCmd = Get-Command pipx -ErrorAction SilentlyContinue

if ($null -ne $UvCmd) {
    Write-Step "Installing ReelVault via uv ($Ref)..."
    & $UvCmd.Source tool install --upgrade --force --python ">=3.11" $InstallSpec
    if ($LASTEXITCODE -ne 0) { throw "uv tool install failed with exit code $LASTEXITCODE." }
    if ($null -eq (Get-Command reelvault -ErrorAction SilentlyContinue)) {
        & $UvCmd.Source tool update-shell | Out-Null
    }
    $InstallMethod = "uv tool"
} elseif ($null -ne $PipxCmd) {
    Write-Step "Installing ReelVault via pipx ($Ref)..."
    & $PipxCmd.Source install --force $InstallSpec
    if ($LASTEXITCODE -ne 0) { throw "pipx install failed with exit code $LASTEXITCODE." }
    if ($null -eq (Get-Command reelvault -ErrorAction SilentlyContinue)) {
        & $PipxCmd.Source ensurepath | Out-Null
    }
    $InstallMethod = "pipx"
} else {
    $PyInfo = Find-Python311
    if ($null -eq $PyInfo) {
        Write-Host ""
        Write-Host "Python 3.11+ was not found on PATH." -ForegroundColor Red
        Write-Host "Install uv (handles Python automatically):" -ForegroundColor Yellow
        Write-Host '  powershell -ExecutionPolicy ByPass -c "irm https://astral.sh/uv/install.ps1 | iex"'
        Write-Host "Or install Python 3.12 via winget:" -ForegroundColor Yellow
        Write-Host "  winget install Python.Python.3.12"
        exit 1
    }

    $VenvDir = Join-Path $env:USERPROFILE ".reelvault\.venv"
    $VenvPy = Join-Path $VenvDir "Scripts\python.exe"
    $BinDir = Join-Path $env:USERPROFILE ".local\bin"
    $CmdPath = Join-Path $BinDir "reelvault.cmd"

    if (-not (Test-Path $VenvPy)) {
        Write-Step "Creating isolated environment at $VenvDir..."
        & $PyInfo.Exe @($PyInfo.Args) -m venv $VenvDir
        if ($LASTEXITCODE -ne 0) { throw "Failed to create virtual environment." }
    }

    Write-Step "Installing ReelVault into $VenvDir..."
    & $VenvPy -m pip install --upgrade pip --quiet
    & $VenvPy -m pip install --upgrade --force-reinstall $InstallSpec
    if ($LASTEXITCODE -ne 0) { throw "pip install failed with exit code $LASTEXITCODE." }

    New-Item -ItemType Directory -Path $BinDir -Force | Out-Null
    $WrapperBody = @'
@echo off
setlocal
if exist "%USERPROFILE%\.reelvault\.venv\Scripts\reelvault.exe" (
    "%USERPROFILE%\.reelvault\.venv\Scripts\reelvault.exe" %*
) else (
    "%USERPROFILE%\.reelvault\.venv\Scripts\python.exe" -m reelvault %*
)
exit /b %errorlevel%
'@
    Set-Content -Path $CmdPath -Value $WrapperBody -Encoding Ascii
    Ensure-UserPathEntry $BinDir
    $InstallMethod = "$VenvDir"
}

Write-Host ""
Write-Step "Running self-check (reelvault --doctor)..."
$RvCmd = Get-Command reelvault -ErrorAction SilentlyContinue
if ($null -ne $RvCmd) {
    & $RvCmd.Source --doctor
} elseif (Test-Path (Join-Path $env:USERPROFILE ".reelvault\.venv\Scripts\reelvault.exe")) {
    & (Join-Path $env:USERPROFILE ".reelvault\.venv\Scripts\reelvault.exe") --doctor
} elseif (Test-Path (Join-Path $env:USERPROFILE ".local\bin\reelvault.cmd")) {
    & (Join-Path $env:USERPROFILE ".local\bin\reelvault.cmd") --doctor
}

Write-Host ""
Write-Host "ReelVault installed via $InstallMethod." -ForegroundColor Green
Write-Host "Open a new terminal if 'reelvault' is not yet recognized, then run: reelvault --help"
