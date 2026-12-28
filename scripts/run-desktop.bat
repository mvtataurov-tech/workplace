@echo off
REM Сборка и запуск десктопной версии workplace в режиме разработки (Windows).
REM
REM Использование:
REM   scripts\run-desktop.bat
REM   scripts\run-desktop.bat -devtools
REM   scripts\run-desktop.bat -width 1440 -height 900
REM
REM Требования: Go, gcc (MinGW-w64 / MSYS2 / tdm64) для CGO,
REM WebView2 Runtime (входит в Windows 10/11).
setlocal

cd /d "%~dp0.."

if not exist go.sum (
    echo ==^> go mod tidy ^(первый запуск^)
    go mod tidy
    if errorlevel 1 exit /b 1
)

where gcc >nul 2>nul
if errorlevel 1 (
    echo предупреждение: gcc не найден в PATH — CGO-сборка может упасть.
    echo   MSYS2: pacman -S mingw-w64-ucrt-x86_64-gcc
)

echo ==^> Сборка workplace-desktop ^(CGO_ENABLED=1^)
if not exist bin mkdir bin
set CGO_ENABLED=1
go build -trimpath -o bin\workplace-desktop.exe .\cmd\workplace-desktop
if errorlevel 1 exit /b 1

echo ==^> Запуск
bin\workplace-desktop.exe %*
endlocal
