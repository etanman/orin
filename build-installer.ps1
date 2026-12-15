# =============================================================================
# Orin - Windows one-click installer build (Inno Setup)
# -----------------------------------------------------------------------------
# Usage:
#   .\build-installer.ps1                      # package existing orin.exe + plugins\dll
#   .\build-installer.ps1 -BuildExe            # rebuild orin.exe via build.ps1 first
#   .\build-installer.ps1 -Version 1.7.0       # override version
#   .\build-installer.ps1 -IsccPath "C:\...\ISCC.exe"   # manual ISCC path
#
# Prereq: Inno Setup 6 installed (https://jrsoftware.org/isinfo.php)
# =============================================================================
param(
    [switch]$BuildExe,          # rebuild orin.exe via build.ps1 before packaging
    [string]$Version = "",
    [string]$IsccPath = ""
)

$ErrorActionPreference = "Stop"
$Root = $PSScriptRoot
Set-Location $Root

# 未显式指定 -Version 时，从根目录 VERSION 文件读取（唯一版本来源）
if (-not $Version) { $Version = (Get-Content "VERSION" -Raw).Trim() }

# ---------- 1) locate ISCC.exe ----------------------------------------------
if ($IsccPath -and (Test-Path $IsccPath)) {
    $Iscc = $IsccPath
} else {
    $candidates = @(
        "${env:ProgramFiles(x86)}\Inno Setup 7\ISCC.exe",
        "$env:ProgramFiles\Inno Setup 7\ISCC.exe",
        "${env:ProgramFiles(x86)}\Inno Setup 6\ISCC.exe",
        "$env:ProgramFiles\Inno Setup 6\ISCC.exe",
        "${env:ProgramFiles(x86)}\Inno Setup 5\ISCC.exe"
    )
    $Iscc = $candidates | Where-Object { Test-Path $_ } | Select-Object -First 1
}

if (-not $Iscc) {
    Write-Host "[ERROR] Inno Setup compiler (ISCC.exe) not found."
    Write-Host "Install Inno Setup 6: https://jrsoftware.org/isinfo.php"
    Write-Host "or pass -IsccPath with the full path to ISCC.exe."
    exit 1
}
Write-Host "ISCC: $Iscc" -ForegroundColor Cyan

# ---------- 2) optional: rebuild orin.exe ------------------------------------
if ($BuildExe) {
    Write-Host ">> Rebuilding orin.exe ..." -ForegroundColor Cyan
    & .\build.ps1 -Output "orin.exe"
    if ($LASTEXITCODE -ne 0) { Write-Host "[ERROR] build.ps1 failed" -ForegroundColor Red; exit $LASTEXITCODE }
}

# ---------- 3) validate inputs -----------------------------------------------
if (-not (Test-Path "orin.exe")) { Write-Host "[ERROR] orin.exe missing. Run build.ps1 or use -BuildExe." -ForegroundColor Red; exit 1 }
$dllCount = @(Get-ChildItem "plugins\*.dll" -ErrorAction SilentlyContinue).Count
if ($dllCount -eq 0) { Write-Host "[ERROR] no dll under plugins\, cannot build self-contained package." -ForegroundColor Red; exit 1 }
Write-Host "Input OK: orin.exe + $dllCount plugin dll(s)" -ForegroundColor Green

# ---------- 4) compile installer ---------------------------------------------
if (-not (Test-Path "dist")) { New-Item -ItemType Directory -Path "dist" | Out-Null }
$out = Join-Path $Root ("dist\orin_" + $Version + "_windows_x64.exe")
if (Test-Path $out) { Remove-Item $out -Force }

Write-Host ">> Compiling installer (version=$Version) ..." -ForegroundColor Cyan
& $Iscc ("/dMyAppVersion=" + $Version) "installer.iss"
$code = $LASTEXITCODE
if ($code -ne 0) {
    Write-Host "[ERROR] ISCC compile failed, exit=$code" -ForegroundColor Red
    exit $code
}

$size = if (Test-Path $out) { [math]::Round((Get-Item $out).Length/1MB, 2) } else { 0 }
Write-Host ">> DONE: $out ($size MB)" -ForegroundColor Green
Write-Host "Double-click the setup.exe to run the wizard, or add /VERYSILENT /SUPPRESSMSGBOXES for silent install." -ForegroundColor DarkGray
