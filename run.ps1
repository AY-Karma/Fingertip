# Fingertip: build and start the PC agent. Extra args go to the agent, e.g.
#   .\run.ps1 -bitrate 10M
#   .\run.ps1 -new-token      (forget paired phones)
$ErrorActionPreference = 'Stop'
# PATH may be stale right after winget installs; refresh it from the registry.
$env:Path = [Environment]::GetEnvironmentVariable('Path', 'Machine') + ';' + [Environment]::GetEnvironmentVariable('Path', 'User')

$go = (Get-Command go -ErrorAction SilentlyContinue).Source
if (-not $go -and (Test-Path 'C:\Program Files\Go\bin\go.exe')) { $go = 'C:\Program Files\Go\bin\go.exe' }
if (-not $go) { $go = "$env:LOCALAPPDATA\phase0-tools\go\bin\go.exe" }  # portable Go (no admin)
if (-not (Test-Path $go)) { throw 'Go not found. Install it: winget install GoLang.Go' }

$ff = (Get-Command ffmpeg -ErrorAction SilentlyContinue).Source
if (-not $ff) { $ff = Get-ChildItem "$env:LOCALAPPDATA\Microsoft\WinGet\Packages\Gyan.FFmpeg*\*\bin\ffmpeg.exe" -ErrorAction SilentlyContinue | Select-Object -First 1 -ExpandProperty FullName }
if (-not $ff) { $ff = Get-ChildItem "$env:LOCALAPPDATA\phase0-tools\ffmpeg\*\bin\ffmpeg.exe" -ErrorAction SilentlyContinue | Select-Object -First 1 -ExpandProperty FullName }
if (-not $ff) { throw 'FFmpeg not found. Install it: winget install Gyan.FFmpeg' }

Push-Location "$PSScriptRoot\agent"
try {
  & $go build -o "$PSScriptRoot\agent\fingertip.exe" .
  if ($LASTEXITCODE -ne 0) { throw 'go build failed' }
} finally { Pop-Location }

& "$PSScriptRoot\agent\fingertip.exe" -ffmpeg $ff @args
