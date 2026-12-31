# Fingertip: make a portable copy for any Windows PC, with nothing to install.
#   .\package.ps1
# Produces dist\Fingertip-windows.zip with fingertip.exe, ffmpeg.exe and
# "Start Fingertip.cmd". Unzip it anywhere on the other PC and double-click
# "Start Fingertip.cmd".
$ErrorActionPreference = 'Stop'

# Reuse run.ps1's tool finding (and one-time installs) without starting the agent.
$env:Path = [Environment]::GetEnvironmentVariable('Path', 'Machine') + ';' + [Environment]::GetEnvironmentVariable('Path', 'User')
$go = (Get-Command go -ErrorAction SilentlyContinue).Source
if (-not $go -and (Test-Path 'C:\Program Files\Go\bin\go.exe')) { $go = 'C:\Program Files\Go\bin\go.exe' }
if (-not $go -and (Test-Path "$env:LOCALAPPDATA\phase0-tools\go\bin\go.exe")) { $go = "$env:LOCALAPPDATA\phase0-tools\go\bin\go.exe" }
if (-not $go) { throw 'Go is needed to build the package. Run .\run.ps1 once (it installs Go), then run this again.' }

$ff = (Get-Command ffmpeg -ErrorAction SilentlyContinue).Source
if (-not $ff) { $ff = Get-ChildItem "$env:LOCALAPPDATA\Microsoft\WinGet\Packages\Gyan.FFmpeg*\*\bin\ffmpeg.exe" -ErrorAction SilentlyContinue | Select-Object -First 1 -ExpandProperty FullName }
if (-not $ff) { $ff = Get-ChildItem "$env:LOCALAPPDATA\phase0-tools\ffmpeg\*\bin\ffmpeg.exe" -ErrorAction SilentlyContinue | Select-Object -First 1 -ExpandProperty FullName }
if (-not $ff) { throw 'FFmpeg is needed. Run .\run.ps1 once (it installs FFmpeg), then run this again.' }

$dist = "$PSScriptRoot\dist"
$dir = "$dist\Fingertip"
if (Test-Path $dir) { Remove-Item -Recurse -Force $dir }
New-Item -ItemType Directory -Force $dir | Out-Null

Push-Location "$PSScriptRoot\agent"
try {
  & $go build -trimpath -buildvcs=false -ldflags '-s -w' -o "$dir\fingertip.exe" .
  if ($LASTEXITCODE -ne 0) { throw 'go build failed' }
} finally { Pop-Location }

Copy-Item $ff "$dir\ffmpeg.exe"   # fingertip.exe looks next to itself first
# Scoop and Chocolatey put a tiny launcher on the PATH, and "shared" builds need
# DLLs next to them. Neither works on another PC.
if ((Get-Item "$dir\ffmpeg.exe").Length -lt 20MB) {
  throw "$ff is not a complete FFmpeg in one file. Install one with: winget install Gyan.FFmpeg"
}
Set-Content -Encoding ascii "$dir\Start Fingertip.cmd" "@echo off`r`ncd /d `"%~dp0`"`r`nfingertip.exe %*`r`npause`r`n"

$zip = "$dist\Fingertip-windows.zip"
if (Test-Path $zip) { Remove-Item -Force $zip }
Compress-Archive -Path "$dir\*" -DestinationPath $zip
$mb = [Math]::Round((Get-Item $zip).Length / 1MB)
Write-Host "Made $zip ($mb MB). Copy it to any Windows 10 or 11 PC, unzip, and double-click 'Start Fingertip.cmd'."
