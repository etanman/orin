# Orin player build script (Windows)
# Usage:
#   .\build.ps1            # release: orin.exe (no console window, stripped)
#   .\build.ps1 -Debug     # debug: keep symbols, allow console log
param(
    [switch]$Debug,           # keep debug info + allow console output
    [string]$Output = "orin.exe"
)

$ErrorActionPreference = "Stop"
Set-Location $PSScriptRoot

# 预先生成 Windows 图标/清单资源（.syso），使 exe 自带 Orin 图标（任务栏/资源管理器/固定图标）
Write-Host "Embedding icon resource (go-winres)..." -ForegroundColor Cyan
& go-winres simply --icon orin-mini.png --manifest gui --out rsrc --arch amd64 `
    --product-name "Orin Player" --file-description "Orin Player" `
    --product-version 1.4.6 --file-version 1.4.6
if ($LASTEXITCODE -ne 0) {
    Write-Host "go-winres failed, exit code $LASTEXITCODE" -ForegroundColor Red
    exit $LASTEXITCODE
}

if ($Debug) {
    Write-Host "Building (debug): go build -o $Output ." -ForegroundColor Cyan
    & go build -o $Output .
} else {
    Write-Host "Building (release): go build -trimpath -ldflags `"-s -w -H=windowsgui`" -o $Output ." -ForegroundColor Cyan
    & go build -trimpath -ldflags "-s -w -H=windowsgui" -o $Output .
}

if ($LASTEXITCODE -ne 0) {
    Write-Host "Build failed, exit code $LASTEXITCODE" -ForegroundColor Red
    exit $LASTEXITCODE
}

$size = if (Test-Path $Output) { (Get-Item $Output).Length } else { 0 }
Write-Host "Build OK: $Output ($([math]::Round($size/1MB,2)) MB)" -ForegroundColor Green
