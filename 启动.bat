@echo off
chcp 65001 >nul
title QueHunHelper
cd /d "%~dp0"

taskkill /F /IM quehun.exe >nul 2>&1
taskkill /F /IM search-wrapper.exe >nul 2>&1
taskkill /F /IM mortal-onnx.exe >nul 2>&1
taskkill /F /IM akagi-bot.exe >nul 2>&1

if not exist "go.mod" (
    if not exist "quehun.exe" (
        echo [Error] quehun.exe not found. Please extract the full release archive.
        pause
        exit /b 1
    )
    quehun.exe %*
    exit /b %errorlevel%
)

if not exist "engine-bin" mkdir "engine-bin"

set NEED_BUILD=0
if not exist "quehun.exe" set NEED_BUILD=1
if not exist "engine-bin\search-wrapper.exe" set NEED_BUILD=1

if "%NEED_BUILD%"=="0" (
    powershell -NoProfile -Command "$base=(Get-Location).Path.TrimEnd('\')+'\'; $t1=(Get-Item 'quehun.exe').LastWriteTimeUtc; $t2=(Get-Item 'engine-bin\search-wrapper.exe').LastWriteTimeUtc; $oldest=if($t1 -lt $t2){$t1}else{$t2}; $newer=Get-ChildItem -Recurse -File -Include '*.go','admin.html','go.mod','go.sum' | Where-Object { $rel=$_.FullName.Substring($base.Length); $rel -notmatch '^(browser-profile|log|\.git)(\\|$)' -and $_.LastWriteTimeUtc -gt $oldest } | Select-Object -First 1; if($newer){ exit 1 } else { exit 0 }"
    if errorlevel 1 set NEED_BUILD=1
)

if "%NEED_BUILD%"=="1" (
    echo [Build] Compiling search-wrapper.exe and quehun.exe ...
    go build -trimpath -ldflags="-s -w" -o "engine-bin\search-wrapper.exe" .\engine\searchengine
    if errorlevel 1 (
        echo [Error] Build search-wrapper.exe failed.
        pause
        exit /b 1
    )
    go build -trimpath -ldflags="-s -w" -o quehun.exe ./src
    if errorlevel 1 (
        echo [Error] Build quehun.exe failed.
        pause
        exit /b 1
    )
)

quehun.exe %*
