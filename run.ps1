# Fingertip: build and start the PC agent. Extra args go to the agent, e.g.
#   .\run.ps1 -bitrate 8M       (default 20M)
#   .\run.ps1 -new-token        (forget paired phones)
# Missing tools are installed once with winget: FFmpeg always, Go only when
# there is no fingertip.exe to run yet.
$ErrorActionPreference = 'Stop'

function Update-PathFromRegistry {
  # PATH may be stale right after winget installs; refresh it from the registry.
  $env:Path = [Environment]::GetEnvironmentVariable('Path', 'Machine') + ';' + [Environment]::GetEnvironmentVariable('Path', 'User')
}

function Install-WithWinget($id, $what) {
  if (-not (Get-Command winget -ErrorAction SilentlyContinue)) {
    throw "$what is missing and winget isn't available. Install $what yourself, then run this again."
  }
  Write-Host "Installing $what (one time)..."
  winget install --id $id -e --accept-source-agreements --accept-package-agreements
  Update-PathFromRegistry
}

function Find-Go {
  $g = (Get-Command go -ErrorAction SilentlyContinue).Source
  if (-not $g -and (Test-Path 'C:\Program Files\Go\bin\go.exe')) { $g = 'C:\Program Files\Go\bin\go.exe' }
  if (-not $g -and (Test-Path "$env:LOCALAPPDATA\phase0-tools\go\bin\go.exe")) { $g = "$env:LOCALAPPDATA\phase0-tools\go\bin\go.exe" }
  $g
}

function Find-FFmpeg {
  $f = (Get-Command ffmpeg -ErrorAction SilentlyContinue).Source
  if (-not $f) { $f = Get-ChildItem "$env:LOCALAPPDATA\Microsoft\WinGet\Packages\Gyan.FFmpeg*\*\bin\ffmpeg.exe" -ErrorAction SilentlyContinue | Select-Object -First 1 -ExpandProperty FullName }
  if (-not $f) { $f = Get-ChildItem "$env:LOCALAPPDATA\phase0-tools\ffmpeg\*\bin\ffmpeg.exe" -ErrorAction SilentlyContinue | Select-Object -First 1 -ExpandProperty FullName }
  $f
}

Update-PathFromRegistry
$exe = "$PSScriptRoot\agent\fingertip.exe"

$go = Find-Go
if (-not $go -and -not (Test-Path $exe)) {
  Install-WithWinget 'GoLang.Go' 'Go'
  $go = Find-Go
  if (-not $go) { throw 'Go still not found. Open a new terminal and run this again.' }
}

$ff = Find-FFmpeg
if (-not $ff) {
  Install-WithWinget 'Gyan.FFmpeg' 'FFmpeg'
  $ff = Find-FFmpeg
  if (-not $ff) { throw 'FFmpeg still not found. Open a new terminal and run this again.' }
}

if ($go) {
  Push-Location "$PSScriptRoot\agent"
  try {
    & $go build -o $exe .
    if ($LASTEXITCODE -ne 0) { throw 'go build failed' }
  } finally { Pop-Location }
} else {
  Write-Host 'Go not found; running the existing fingertip.exe without rebuilding.'
}

& $exe -ffmpeg $ff @args
