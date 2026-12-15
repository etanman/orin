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

# 版本号唯一来源：根目录 VERSION 文件
$Version = (Get-Content "VERSION" -Raw).Trim()

# miniaudio (malgo) 通过 cgo 集成，需要 MSYS2 ucrt64 gcc 工具链。
# 必须把 MSYS2 bin 前置到 PATH，否则 gcc 找不到其子程序，链接会静默失败
# （link.exe: running gcc.exe failed: exit status 1，无可见错误信息）。
if (Test-Path "C:\msys64\ucrt64\bin\gcc.exe") {
    $env:Path = "C:\msys64\ucrt64\bin;C:\msys64\usr\bin;" + $env:Path
    $env:CC   = "C:\msys64\ucrt64\bin\gcc.exe"
    $env:CXX  = "C:\msys64\ucrt64\bin\g++.exe"
    $env:CGO_ENABLED = "1"
}

# 预先生成 Windows 图标/清单资源（.syso），使 exe 自带 Orin 图标（任务栏/资源管理器/固定图标）
Write-Host "Embedding icon resource (go-winres)..." -ForegroundColor Cyan
& go-winres simply --icon orin-mini.png --manifest gui --out rsrc --arch amd64 `
    --product-name "Orin" --file-description "Orin" `
    --product-version $Version --file-version $Version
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
