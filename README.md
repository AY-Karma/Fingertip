<p align="center">
  <img src="docs/assets/logo.svg" width="96" alt="Fingertip logo: a fingertip pressing a screen">
</p>

<h1 align="center">Fingertip</h1>

<p align="center">
  Use your Windows PC from your iPhone, over your home Wi-Fi.<br>
  The screen streams to the phone. Your touches and typing go back as mouse and keyboard.
</p>

<p align="center">
  <img src="https://img.shields.io/badge/PC-Windows%2010%20%7C%2011-2b2f36?style=flat-square" alt="Windows 10 or 11">
  <img src="https://img.shields.io/badge/GPU-NVIDIA%20%7C%20AMD%20%7C%20Intel%20%7C%20none-2b2f36?style=flat-square" alt="NVIDIA, AMD, Intel or no GPU">
  <img src="https://img.shields.io/badge/phone-any%20browser-2b2f36?style=flat-square" alt="Any phone browser">
</p>

There's no App Store app. The phone side is a web page. It opens in whatever browser your phone uses (Safari, Chrome, Edge or Firefox), and you can add it to your Home Screen so it opens full screen like an app. Nothing leaves your home network.

<p align="center">
  <img src="docs/assets/hero.svg" width="100%" alt="A fingertip touches an iPhone showing a Windows desktop, and the laptop clicks the same spot">
</p>

<p align="center">
  <img src="docs/assets/numbers.svg" width="100%" alt="1440p at 60 fps, 65 ms delay on 5 GHz Wi-Fi, 0.6% PC CPU while streaming">
</p>

## Quick start

Pick how you want to run it. The phone part is the same either way.

<details name="setup" open>
<summary><b>From this folder</b> (installs what's missing)</summary>

1. **Start it.**
   ```powershell
   powershell -ExecutionPolicy Bypass -File .\run.ps1
   ```
   The first run installs FFmpeg, and Go if needed, with winget. Windows may ask for permission once.
2. **Allow network access** when Windows asks about `fingertip.exe`. Tick **Public** too if your Wi-Fi is marked Public.

To start it from any folder by typing `fingertip`, run this once from this folder, then open a new terminal.

```cmd
powershell -NoProfile -Command "$d=(Get-Location).Path; $p=[Environment]::GetEnvironmentVariable('Path','User'); if (($p -split ';') -notcontains $d) { [Environment]::SetEnvironmentVariable('Path', ($p.TrimEnd(';') + ';' + $d), 'User') }"
```

</details>

<details name="setup">
<summary><b>Portable zip</b> (for another PC, nothing to install)</summary>

1. On a PC that already runs Fingertip, make the zip.
   ```powershell
   powershell -ExecutionPolicy Bypass -File .\package.ps1
   ```
   It writes `dist\Fingertip-windows.zip` (about 90 MB, most of it FFmpeg).
2. Copy the zip to the other PC, unzip it anywhere and double-click **Start Fingertip.cmd**.
3. **Allow network access** when Windows asks about `fingertip.exe`. If Windows SmartScreen warns about an unknown app, choose More info, then Run anyway.

</details>

Then on the phone:

1. **Scan the QR code** in the PC's window with the camera. It opens in your default browser.
2. **Add it to your Home Screen.** Settings in the app shows the steps for your browser. The saved icon is already paired, so next time you just tap it.

> [!IMPORTANT]
> Put the phone on your router's **5 GHz** network. On 2.4 GHz the delay was about 170 ms in testing, and the picture froze more often.

### What it runs on

| | |
|---|---|
| PC | Windows 10 or 11 |
| Video encoder | Picked on its own at start. NVIDIA (NVENC), AMD (AMF) and Intel (Quick Sync) graphics encode on the graphics chip. Without one, the CPU encodes at 30 fps, which costs more CPU. |
| Phone | iPhone with Safari, Chrome, Edge or Firefox. Android with Chrome should work the same way. |
| Network | Phone and PC on the same Wi-Fi |

## Using it

<p align="center">
  <img src="docs/assets/phone-app.svg" width="100%" alt="The phone app with its toolbar, Keys bar, yellow dot and toolbar handle labelled">
</p>

Open a section below to see how it works.

<details name="controls" open>
<summary><b>Trackpad</b> (default). Works like a laptop trackpad.</summary>

<p align="center">
  <img src="docs/assets/gestures.svg" width="100%" alt="Gestures: drag, tap, hold then drag, two-finger tap, two-finger drag, pinch, three-finger tap, and a tap in Touch mode">
</p>

| Gesture | Does |
|---|---|
| Drag one finger | Move the pointer. A faster swipe goes further. |
| Tap | Left-click |
| Hold, then drag | Drag windows and files, or select text |
| Two-finger tap | Right-click |
| Two-finger drag | Scroll, with momentum |
| Pinch | Zoom the picture on the phone. It follows the pointer. |
| Three-finger tap | Show or hide the keyboard |

</details>

<details name="controls">
<summary><b>Touch</b>. Click right where you tap.</summary>

| Gesture | Does |
|---|---|
| Tap | Click there |
| Drag | Drag from there |
| Hold | Right-click there |

Touches near the edge of the picture land exactly on the PC's edge, so the taskbar, close buttons and scrollbars are easy to hit.

</details>

<details name="controls">
<summary><b>Zoom</b>. Look closer without touching the PC.</summary>

Pinch to magnify, drag to look around, double-tap to zoom in or back out. Nothing reaches the PC until you turn Zoom off.

</details>

<details name="controls">
<summary><b>Keys bar</b>. Keys the phone keyboard doesn't have.</summary>

<kbd>Esc</kbd> <kbd>Tab</kbd> <kbd>Ctrl</kbd> <kbd>Alt</kbd> <kbd>Shift</kbd> <kbd>Win</kbd> <kbd>←</kbd> <kbd>↑</kbd> <kbd>↓</kbd> <kbd>→</kbd>

Plus shortcuts for Copy, Paste, Paste from phone, Undo, Start, Switch app, Desktop and Close app.

<kbd>Ctrl</kbd>, <kbd>Alt</kbd>, <kbd>Shift</kbd> and <kbd>Win</kbd> stay down for the next key. Tap <kbd>Ctrl</kbd>, type `s`, and the PC gets <kbd>Ctrl</kbd>+<kbd>S</kbd>. The bar closes when you go back to the screen.

</details>

<details name="controls">
<summary><b>Clipboard</b>. Copy on one, paste on the other.</summary>

| From | To | How |
|---|---|---|
| PC | Phone | Copy text on the PC, then touch the phone screen once. "Copied from PC" flashes. |
| Phone | PC | Keys, then **Paste from phone**. Tap the box, tap Paste. It's pasted where the PC's cursor is. |

Only text syncs. Phone browsers let a page write the clipboard only right after a touch, and won't let it read the clipboard by itself, so each direction takes one tap.

</details>

## How it works

```mermaid
flowchart LR
  subgraph PC["Windows PC"]
    S["Screen"] --> E["FFmpeg capture<br>H.264 encoder"]
    I["Mouse and keyboard<br>(SendInput)"]
  end
  subgraph Phone["Phone browser"]
    V["Video"]
    G["Gestures and keys"]
  end
  E -- "WebRTC video, UDP 8189" --> V
  G -- "WebRTC data channel" --> I
```

The PC runs a small Go program, the agent. It captures the screen with FFmpeg, encodes it, preferably on the graphics chip, and streams it to the phone's browser over WebRTC. The page turns gestures into mouse and keyboard messages, and the agent plays them back with Windows SendInput. The page itself and the connection setup go over HTTP on port 8080.

### When the Wi-Fi gets worse

Once a second the phone reports packet loss, resends, ping time and buffering. When the link struggles, the PC lowers the bitrate one step at a time. It stays 1440p.

```mermaid
xychart-beta
  title "Bitrate steps (Mbit/s). 60 fps, the last step 30 fps"
  x-axis ["Top", "2", "3", "4", "5", "6", "7", "Last"]
  y-axis "Mbit/s" 0 --> 20
  bar [20, 14, 10, 7, 5, 3.6, 2.4, 1.6]
```

It steps down after two bad seconds and climbs back after several clean ones. If part of the picture is lost for good, the PC sends a fresh full frame within about half a second instead of leaving the picture frozen. Each change starts a new encoder next to the running one and switches over on its first frame, so the picture keeps moving.

### Load on the PC

Measured on a laptop with an RTX 3060 at 1440p.

| | No phone connected | Streaming |
|---|---|---|
| CPU | 0% | about 0.6% with the NVIDIA encoder. The CPU encoder took about 4% on a mostly still screen, more with video. |
| RAM | 24 MB | about 150 MB |
| GPU | none | NVENC 10 to 20% busy, about 250 MB VRAM. It's a separate chip from the 3D cores, so games and apps keep their GPU. |
| Network | none | up to 20 Mbit/s on your Wi-Fi only |

A still screen sends no frames at all. Streaming stops while the phone is locked or the app is in the background.

## Options

Pass these to `run.ps1`, `fingertip` or `Start Fingertip.cmd`.

| Option | Default | Does |
|---|---|---|
| `-bitrate` | `20M` | Top bitrate. Try `8M` if your Wi-Fi is busy. |
| `-adaptive` | `true` | Lower the bitrate on its own when the Wi-Fi struggles. `-adaptive=false` keeps it fixed. |
| `-encoder` | `auto` | Force one: `nvenc`, `amf`, `qsv` or `x264` (CPU) |
| `-fps` | `60` | Frame rate. 30 with the CPU encoder. |
| `-output` | `0` | Which monitor to stream. `0` is the main one. |
| `-new-token` | | Unpair every phone and make a new QR code |
| `-http`, `-udp` | `8080`, `8189` | Ports for the page and for video |
| `-ffmpeg` | | Path to `ffmpeg.exe`, if it isn't found on its own |

## Troubleshooting

| Problem | Fix |
|---|---|
| The phone says it can't reach the PC | Check both are on the same Wi-Fi. Then check the Windows firewall allows `fingertip.exe` on Public networks, and that no Block rule exists for it. |
| "This phone is not paired" | Scan the QR code in the PC's window again. |
| Laggy, or the picture freezes | Move the phone to the 5 GHz network. Turn on **Show connection stats** in Settings to see loss and delay. |
| A yellow dot in the corner | The Wi-Fi is weak, or the PC has lowered the quality to keep the picture smooth. It clears when the link improves. |
| "No video encoder works on this PC" | Update the graphics driver. If it still fails, try `-encoder x264`. |
| Admin prompts or the lock screen ignore touches | Windows blocks simulated input there. See Limits. |

## Limits

- Admin prompts (UAC) and the lock screen can't be controlled yet.
- One phone at a time. A new connection replaces the old one.
- One monitor at a time. `-output` picks which.
- No audio yet. The clipboard syncs text only.

> [!WARNING]
> The page is served over plain HTTP and the pairing key is part of its link. Use Fingertip on a home network you trust, not on public Wi-Fi.

<details>
<summary>Development</summary>

```text
agent/
  main.go              flags, HTTP server, pairing, QR code
  session.go           one phone connection (WebRTC)
  encoder.go           encoder choice, FFmpeg capture, switching, adaptive bitrate
  input_windows.go     mouse and keyboard via SendInput
  clipsync.go          clipboard sync
  web/                 the phone app (plain HTML, CSS, JS, no build step)
  cmd/probe/           a fake phone for smoke tests
run.ps1                install what's missing, build and run
package.ps1            build the portable zip
```

From `agent/`, `go run ./cmd/probe -key <key>` acts as a phone. It checks pairing, video and the control channel. Add `-full` to also check keyframe requests, the bitrate steps and clipboard sync. That run replaces the text on your PC clipboard. The key is in `%APPDATA%\Fingertip\config.json`.

[docs/STATUS.md](docs/STATUS.md) has the project status. [docs/phase0-latency-verdict.md](docs/phase0-latency-verdict.md) has the latency tests behind the design.

</details>
