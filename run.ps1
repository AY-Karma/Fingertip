# Fingertip: build and start the PC agent. Extra args go to the agent, e.g.
#   .\run.ps1 -bitrate 8M       (default 20M)
#   .\run.ps1 -new-token        (forget paired phones)
#   .\run.ps1 autostart on      (always ready: starts hidden at sign-in)
#   .\run.ps1 autostart off     (stop that)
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
  winget install --id $id -e --source winget --accept-source-agreements --accept-package-agreements
  $script:wingetCode = $LASTEXITCODE   # not 0 when it's already there, so the caller looks for the tool itself
  Update-PathFromRegistry
}

function Get-NotFoundMessage($what) {
  if ($wingetCode) { return "$what could not be installed (winget error $wingetCode, see above). Install $what yourself, then run this again." }
  "$what still not found. Open a new terminal and run this again."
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

function Stop-Fingertip {
  # Only this folder's copy. Its FFmpeg stops with it.
  Get-Process fingertip -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq $exe } | ForEach-Object {
    cmd /c "taskkill /PID $($_.Id) >nul 2>&1"   # ask first, so the hidden copy takes its icon by the clock away
    if ($_.WaitForExit(2000)) { return }
    Stop-Process -Id $_.Id -Force -ErrorAction SilentlyContinue   # it may have just stopped by itself
    $_.WaitForExit(5000) | Out-Null
  }
}

function Enable-Autostart($ffmpeg, $extra) {
  # The launcher runs fingertip.exe without any window (see agent\cmd\hidden).
  $quoted = @($extra | Where-Object { $_ } | ForEach-Object { if ($_ -match '\s') { "`"$_`"" } else { $_ } })
  $argLine = "`"$exe`" -background -ffmpeg `"$ffmpeg`" $($quoted -join ' ')".Trim()
  $action = New-ScheduledTaskAction -Execute "`"$launcher`"" -Argument $argLine
  # Checks every minute while you're signed in, so it starts within a minute of
  # sign-in and comes back if it ever stops. A check does nothing if it's running.
  $trigger = New-ScheduledTaskTrigger -Once -At (Get-Date).Date -RepetitionInterval (New-TimeSpan -Minutes 1)
  # Priority 4 is normal. The default, 7, would run the screen capture below
  # every other program, so a busy PC would make the picture stutter.
  $settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -StartWhenAvailable `
    -MultipleInstances IgnoreNew -ExecutionTimeLimit ([TimeSpan]::Zero) -Priority 4
  $user = [Security.Principal.WindowsIdentity]::GetCurrent().Name
  $principal = New-ScheduledTaskPrincipal -UserId $user -LogonType Interactive -RunLevel Limited
  Register-ScheduledTask -TaskName $taskName -Action $action -Trigger $trigger -Settings $settings -Principal $principal `
    -Description 'Keeps Fingertip ready so a paired phone can connect at any time.' -Force | Out-Null
  Start-ScheduledTask -TaskName $taskName
}

Update-PathFromRegistry
$taskName = 'Fingertip'
$autostart = $null
$rest = @($args)
if ($rest.Count -gt 0 -and $rest[0] -eq 'autostart') {
  if ($rest.Count -lt 2 -or $rest[1] -notin 'on', 'off') { throw 'Use: fingertip autostart on   or   fingertip autostart off' }
  $autostart = $rest[1]
  $rest = @($rest | Select-Object -Skip 2)
  # It would make a new key at every start, so no phone would stay paired.
  if ($rest -match '^--?new-token') { throw 'Run "fingertip -new-token" by itself first, then turn autostart on.' }
}
$exe = "$PSScriptRoot\agent\fingertip.exe"
$launcher = "$PSScriptRoot\agent\fingertip-hidden.exe"

if ($autostart -eq 'off') {
  if (Get-ScheduledTask -TaskName $taskName -ErrorAction SilentlyContinue) { Unregister-ScheduledTask -TaskName $taskName -Confirm:$false }
  Stop-Fingertip
  Write-Host 'Autostart is off and Fingertip is stopped. Type "fingertip" to start it yourself.'
  return
}

$go = Find-Go
if (-not $go -and -not (Test-Path $exe)) {
  Install-WithWinget 'GoLang.Go' 'Go'
  $go = Find-Go
  if (-not $go) { throw (Get-NotFoundMessage 'Go') }
}

$ff = Find-FFmpeg
if (-not $ff) {
  Install-WithWinget 'Gyan.FFmpeg' 'FFmpeg'
  $ff = Find-FFmpeg
  if (-not $ff) { throw (Get-NotFoundMessage 'FFmpeg') }
}

# Build next to the running copy, so a failed build doesn't leave you without one.
$new = "$PSScriptRoot\agent\fingertip.new.exe"
$newLauncher = "$PSScriptRoot\agent\fingertip-hidden.new.exe"
if ($go) {
  if (Test-Path $exe) { Copy-Item $exe $new -Force }   # lets Go skip the work when nothing changed
  Push-Location "$PSScriptRoot\agent"
  try {
    & $go build -trimpath -buildvcs=false -ldflags '-s -w' -o $new .   # no debug tables: a third smaller; no Git details: no new build after each commit
    $ok = $LASTEXITCODE -eq 0
    if ($ok -and $autostart -eq 'on') {
      & $go build -trimpath -buildvcs=false -ldflags '-s -w -H windowsgui' -o $newLauncher ./cmd/hidden
      $ok = $LASTEXITCODE -eq 0
    }
    if (-not $ok) {
      Remove-Item $new, $newLauncher -Force -ErrorAction SilentlyContinue
      throw 'go build failed. A copy that was already running still is.'
    }
  } finally { Pop-Location }
} elseif ($autostart -eq 'on' -and -not (Test-Path $launcher)) {
  throw 'Autostart needs Go once, to build its launcher. Install Go, then run this again.'
} else {
  Write-Host 'Go not found; running the existing fingertip.exe without rebuilding.'
}

# The hidden copy holds the port and the .exe, so it makes way now. With
# autostart on it comes back within a minute after you press Ctrl+C here.
Stop-Fingertip
if ($go) {
  for ($try = 1; ; $try++) {   # antivirus or OneDrive may hold the file for a moment
    try {
      if (Test-Path $new) { Move-Item $new $exe -Force }
      if ($autostart -eq 'on') { Move-Item $newLauncher $launcher -Force }
      break
    } catch {
      if ($try -ge 10) { throw }
      Start-Sleep -Milliseconds 500
      Stop-Fingertip   # the every-minute check may have started it again
    }
  }
}

if ($autostart -eq 'on') {
  Enable-Autostart $ff $rest
  Write-Host 'Autostart is on. Fingertip runs hidden now and after every sign-in.'
  Write-Host 'Tap the Fingertip icon on your phone to connect. Click the icon by the clock for the QR code, paired phones and help.'
  Write-Host 'To stop: fingertip autostart off'
  return
}

& $exe -ffmpeg $ff @rest
