# PROTOTYPE - Phase 0 latency spike. One command: .\run.ps1  (extra args go to the host, e.g. .\run.ps1 -bitrate 8M)
$ErrorActionPreference = 'Stop'
# PATH may be stale right after winget installs; refresh it from the registry.
$env:Path = [Environment]::GetEnvironmentVariable('Path', 'Machine') + ';' + [Environment]::GetEnvironmentVariable('Path', 'User')

$go = (Get-Command go -ErrorAction SilentlyContinue).Source
if (-not $go -and (Test-Path 'C:\Program Files\Go\bin\go.exe')) { $go = 'C:\Program Files\Go\bin\go.exe' }
if (-not $go) { $go = "$env:LOCALAPPDATA\phase0-tools\go\bin\go.exe" }  # portable Go fallback (no admin)
if (-not (Test-Path $go)) { throw 'Go not found. Install: winget install GoLang.Go' }

$ff = (Get-Command ffmpeg -ErrorAction SilentlyContinue).Source
if (-not $ff) { $ff = Get-ChildItem "$env:LOCALAPPDATA\Microsoft\WinGet\Packages\Gyan.FFmpeg*\*\bin\ffmpeg.exe" -ErrorAction SilentlyContinue | Select-Object -First 1 -ExpandProperty FullName }
if (-not $ff) { $ff = Get-ChildItem "$env:LOCALAPPDATA\phase0-tools\ffmpeg\*\bin\ffmpeg.exe" -ErrorAction SilentlyContinue | Select-Object -First 1 -ExpandProperty FullName }
if (-not $ff) { throw 'ffmpeg not found. Install: winget install Gyan.FFmpeg' }

Push-Location "$PSScriptRoot\host"
try {
  & $go build -o "$PSScriptRoot\host\phase0-host.exe" .
  if ($LASTEXITCODE -ne 0) { throw 'go build failed' }
} finally { Pop-Location }

& "$PSScriptRoot\host\phase0-host.exe" -ffmpeg $ff @args
