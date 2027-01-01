# Fingertip: make the files for other Windows PCs. Nothing gets installed here.
#   .\package.ps1
# Produces in dist\:
#   Fingertip-Setup.exe     one file: double-click it, done
#   Fingertip-windows.zip   the same without installing: unzip, double-click "Start Fingertip.cmd"
# It needs Go. FFmpeg is downloaded once into dist\tools, or give your own:
#   .\package.ps1 -FFmpeg C:\path\to\ffmpeg.exe
param([string]$FFmpeg, [string]$Version = (Get-Date).ToString('yyyy.M.d'))
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

# The same places as in run.ps1.
$env:Path = [Environment]::GetEnvironmentVariable('Path', 'Machine') + ';' + [Environment]::GetEnvironmentVariable('Path', 'User')
$go = (Get-Command go -ErrorAction SilentlyContinue).Source
if (-not $go -and (Test-Path 'C:\Program Files\Go\bin\go.exe')) { $go = 'C:\Program Files\Go\bin\go.exe' }
if (-not $go -and (Test-Path "$env:LOCALAPPDATA\phase0-tools\go\bin\go.exe")) { $go = "$env:LOCALAPPDATA\phase0-tools\go\bin\go.exe" }
if (-not $go) { throw 'Go is needed to build this. Run .\run.ps1 once (it installs Go), then run this again.' }

$dist = "$PSScriptRoot\dist"
$tools = "$dist\tools"
New-Item -ItemType Directory -Force $tools | Out-Null

# The "essentials" build has every encoder Fingertip uses and is half the size of
# the full one that winget installs. The version is fixed and its SHA-256 checked,
# so nobody can slip in another file. The hash is the one that gyan.dev publishes.
$license = "$tools\FFmpeg-license.txt"
if (-not $FFmpeg) {
  $FFmpeg = "$tools\ffmpeg.exe"
  if (-not (Test-Path $FFmpeg) -or -not (Test-Path $license)) {
    $name = 'ffmpeg-9.1-essentials_build'
    $hash = 'B9BBBB3ACECE000CBEEC994F856649354E52C773807841E78908374B24D658FD'
    $zip = "$tools\$name.zip"
    if (-not (Test-Path $zip) -or (Get-FileHash $zip).Hash -ne $hash) {
      Write-Host 'Downloading FFmpeg (120 MB, one time)...'
      [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
      (New-Object Net.WebClient).DownloadFile("https://github.com/GyanD/codexffmpeg/releases/download/9.1/$name.zip", $zip)
    }
    if ((Get-FileHash $zip).Hash -ne $hash) { Remove-Item $zip; throw 'The FFmpeg download is damaged or not the expected file. Run this again.' }
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    $z = [IO.Compression.ZipFile]::OpenRead($zip)
    try {
      foreach ($f in @{ 'bin/ffmpeg.exe' = $FFmpeg; 'LICENSE' = $license }.GetEnumerator()) {
        [IO.Compression.ZipFileExtensions]::ExtractToFile($z.GetEntry("$name/$($f.Key)"), $f.Value, $true)
      }
    } finally { $z.Dispose() }
    # FFmpeg's licence asks for this when it is passed on.
    Add-Content -Encoding ascii $license "`r`n`r`nffmpeg.exe is FFmpeg 9.1 (essentials build by gyan.dev), a program of its own, unchanged.`r`nSource code: https://github.com/FFmpeg/FFmpeg and https://www.gyan.dev/ffmpeg/builds/"
    Remove-Item $zip
  }
}
# Scoop, Chocolatey and winget put a tiny launcher on the PATH, and "shared" builds
# need DLLs next to them. Neither works on another PC.
if ((Get-Item $FFmpeg).Length -lt 20MB) { throw "$FFmpeg is not a complete FFmpeg in one file." }

$dir = "$dist\Fingertip"
if (Test-Path $dir) { Remove-Item -Recurse -Force $dir }
New-Item -ItemType Directory -Force $dir | Out-Null
$box = "$PSScriptRoot\agent\cmd\setup\box.bin"
$pack = "$tools\pack.exe"
$setup = "$dist\Fingertip-Setup.exe"

function Invoke-Go($out, $flags, $what, $tags = '') {
  & $go build -trimpath -buildvcs=false "-tags=$tags" -ldflags "-s -w $flags" -o $out $what
  if ($LASTEXITCODE -ne 0) { throw 'go build failed' }
}
function Invoke-Pack { & $pack @args; if ($LASTEXITCODE -ne 0) { throw 'packing failed' } }

Push-Location "$PSScriptRoot\agent"
try {
  Invoke-Go $pack '' ./cmd/pack
  Invoke-Go "$dir\fingertip.exe" '' .
  Invoke-Go "$dir\fingertip-hidden.exe" '-H windowsgui' ./cmd/hidden
  Invoke-Go "$tools\uninstall.exe" "-H windowsgui -X main.version=$Version" ./cmd/setup
  Invoke-Pack brand "$dir\fingertip.exe" 'Fingertip' $Version
  Invoke-Pack brand "$dir\fingertip-hidden.exe" 'Fingertip' $Version
  Invoke-Pack brand "$tools\uninstall.exe" 'Uninstall Fingertip' $Version
  Copy-Item $FFmpeg "$dir\ffmpeg.exe"   # fingertip.exe looks next to itself first
  if (Test-Path $license) { Copy-Item $license $dir }

  # The licences of everything that is built in. Theirs ask for it.
  $mit = Get-Content -Raw "$PSScriptRoot\LICENSE"
  $all = @("Fingertip`n`n$mit", "QOA, the sound's sample coding (https://github.com/phoboslab/qoa)`n`n" + ($mit -replace 'Copyright \(c\).*', 'Copyright (c) 2023 Dominic Szablewski'),
    "Go (https://go.dev)`n`n" + (Get-Content -Raw (Join-Path (& $go env GOROOT) 'LICENSE')))
  foreach ($m in (& $go list -deps -f '{{with .Module}}{{.Path}}|{{.Version}}|{{.Dir}}{{end}}' . ./cmd/hidden ./cmd/setup | Sort-Object -Unique)) {
    $name, $version, $at = $m -split '\|'
    if (-not $version) { continue } # Fingertip itself
    $texts = @(Get-ChildItem $at -File | Where-Object Name -match '^(LICENSE|NOTICE|COPYING)')
    if (-not $texts) { throw "$name has no licence file" }
    $all += "$name $version`n`n" + (($texts | ForEach-Object { Get-Content -Raw $_.FullName }) -join "`n")
  }
  Set-Content -Encoding utf8 "$dir\Licenses.txt" ($all -join ("`n" + '=' * 78 + "`n`n"))

  Write-Host 'Packing (one or two minutes the first time)...'
  $files = @(Get-ChildItem $dir -File | ForEach-Object { $_.FullName }) + "$tools\uninstall.exe"
  Invoke-Pack box $box $tools @files
  Invoke-Go $setup "-H windowsgui -X main.version=$Version" ./cmd/setup 'box'
  Invoke-Pack brand $setup 'Fingertip Setup' $Version
} finally {
  Pop-Location
  if (Test-Path $box) { Remove-Item $box }
}

# Opens the window. Options given to it go to fingertip.exe.
Set-Content -Encoding ascii "$dir\Start Fingertip.cmd" "@echo off`r`nstart `"`" `"%~dp0fingertip-hidden.exe`" `"%~dp0fingertip.exe`" -background -window %*`r`n"
$zip = "$dist\Fingertip-windows.zip"
if (Test-Path $zip) { Remove-Item -Force $zip }
Compress-Archive -Path "$dir\*" -DestinationPath $zip

foreach ($f in $setup, $zip) { Write-Host ('{0}  ({1:N0} MB)' -f $f, ((Get-Item $f).Length / 1MB)) }
Write-Host 'Give people Fingertip-Setup.exe. It works on 64-bit Windows 10 and 11.'
