<p align="center">
  <img src="docs/assets/logo.svg" width="96" alt="Fingertip logo: a fingertip and its touch ripple">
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
  <img src="docs/assets/numbers.svg" width="100%" alt="1440p at 60 fps, 65 ms delay on 5 GHz Wi-Fi, 0.9% PC CPU while streaming">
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
> Use the Wi-Fi band with the stronger signal where you sit. Close to the router that's usually **5 GHz**. Further away or behind walls, **2.4 GHz** is often faster and steadier. Fingertip adapts to either.

### Always ready

Turn on autostart and you can connect at any time by tapping the icon on your phone, without going to the PC first.

```cmd
fingertip autostart on
```

Fingertip then runs without a window. It starts within a minute of signing in to Windows, and comes back if it stops. If the PC's screen has turned off, connecting turns it back on.

> [!NOTE]
> The PC has to be on, awake, signed in and unlocked. Fingertip doesn't change when your PC sleeps, and a sleeping PC can't be reached from the phone.

| To | Do this |
|---|---|
| Stop it | `fingertip autostart off` |
| See the QR code again, for a new phone | Type `fingertip`. It takes over from the hidden copy, which returns within a minute after you press <kbd>Ctrl</kbd>+<kbd>C</kbd>. |
| Use your own settings | Add them at the end, such as `fingertip autostart on -bitrate 8M` |

This needs the `fingertip` command from the first setup section above, and isn't in the portable zip yet.

> [!TIP]
> Want the PC to stay awake so you can always reach it? Turn autostart on with `fingertip autostart on -awake`. It then stays awake while it's plugged in or a phone is connected. Run `fingertip autostart on` again to go back.

### What it runs on

| | |
|---|---|
| PC | Windows 10 or 11 |
| Video encoder | Picked on its own at start. NVIDIA (NVENC), AMD (AMF) and Intel (Quick Sync) graphics encode on the graphics chip. Without one, the CPU encodes at 30 fps, which costs more CPU. |
| Phone | iPhone with Safari, Chrome, Edge or Firefox. Android with Chrome should work the same way. |
| Network | Phone and PC on the same Wi-Fi |

> [!WARNING]
> **Read this before you use Fingertip.** A paired phone can see your screen and use your mouse, keyboard and clipboard, as if it were sitting at your PC.
>
> **Your link is the key**
> - The QR code, the link and the Home Screen icon all contain your pairing key. Anyone on your network who has it can control your PC. Don't share them, post screenshots of them or sync the link as a bookmark.
> - The key doesn't expire, and the PC doesn't ask before a paired phone connects.
> - Lost your phone, or think someone has the link? Run `fingertip -new-token`. It unpairs every phone and shows a new QR code.
>
> **Your network**
> - Use it only on Wi-Fi you trust. Not in a café, hotel, office or dorm, and not on a guest network.
> - The page loads over plain HTTP, not HTTPS. Someone on the same network could read your key as the phone connects. The video, typing and clipboard that follow are encrypted.
> - If you allowed **Public** networks in the Windows firewall, Fingertip can be reached on every Wi-Fi the PC joins. Run `fingertip autostart off` before you take the PC somewhere else.
> - Fingertip refuses devices outside the PC's own network. Still, never open ports 8080 or 8189 on your router. It isn't built to face the internet.
>
> **Your PC**
> - With autostart on, Fingertip runs without a window, so nothing on the PC shows that it's there or that a phone is connected.
> - Fingertip only works while the PC is unlocked, and an unlocked PC can be used by anyone near it. Lock it when you don't need the phone connection.
> - While a phone is connected, any text you copy on the PC is sent to it, passwords included.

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
| Tap | Click there. Tap twice to double-click; the second tap doesn't have to hit the exact spot. |
| Drag | Drag from there |
| Hold, or two-finger tap | Right-click there |
| Two-finger drag | Scroll what's under your fingers |
| Pinch | Zoom the picture on the phone |

With `-output`, touches land on the monitor you see on the phone, not on the main one.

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

It steps down after two bad seconds and climbs back after several clean ones. Each step starts a new encoder next to the running one and switches over on its first frame, so the picture keeps moving. If part of the picture is lost for good, the PC sends a fresh full frame. That takes about 0.1 seconds while the screen is moving and half a second when it's still.

### Load on the PC

Measured on a laptop with an RTX 3060, streaming 1440p to an iPhone.

<p align="center">
  <img src="docs/assets/load.svg" width="100%" alt="Load on the PC. Waiting for a phone: 0% CPU and 60 MB of memory. Connected: 0.9% CPU, 165 MB of memory, 15% of the video encoder, 6% of the rest of the GPU, 216 MB of graphics memory and 5.6 Mbit/s of Wi-Fi.">
</p>

On a PC without a supported graphics chip, the CPU does the encoding. That took about 4% on a mostly still screen, and takes more with video.

Wi-Fi use follows what changes on the screen. In tests at the 20 Mbit/s setting, typing used under 0.1 Mbit/s, scrolling a page about 9, and full-screen video the full 20. A still screen sends no frames at all. Streaming stops while the phone is locked or the app is in the background.

## Options

Pass these to `run.ps1`, `fingertip` or `Start Fingertip.cmd`.

| Option | Default | Does |
|---|---|---|
| `-bitrate` | `20M` | The most the video may use. Try `8M` if your Wi-Fi is busy. Write the `M` or `k`: a plain `20` means 20 bits per second and is refused. |
| `-adaptive` | `true` | Lower the bitrate on its own when the Wi-Fi struggles. `-adaptive=false` keeps it fixed. |
| `-encoder` | `auto` | Force one: `nvenc`, `amf`, `qsv` or `x264` (CPU). If it doesn't work on this PC, Fingertip says so and stops (with autostart, it tries again when a phone connects). |
| `-fps` | `60` | Frame rate, 1 to 1000. 30 with the CPU encoder unless you set it. |
| `-output` | `0` | Which monitor to stream. `0` is the main one. The numbers count the monitors on the first graphics card. |
| `-awake` | off | Keep the PC awake while it's plugged in or a phone is connected. Off, the PC sleeps as usual. |
| `-new-token` | | Unpair every phone and make a new QR code |
| `-http`, `-udp` | `8080`, `8189` | Ports for the page and for video |
| `-ffmpeg` | | Path to `ffmpeg.exe`, if it isn't found on its own |

## Troubleshooting

| Problem | Fix |
|---|---|
| The phone says it can't reach the PC | Check both are on the same Wi-Fi. Fingertip refuses phones on another network, such as a guest network, a VPN or mobile data. Then check the Windows firewall allows `fingertip.exe` on Public networks, and that no Block rule exists for it. |
| The icon worked before, but not now | Check the PC is on, signed in and not asleep, and that Fingertip is running. If the router gave the PC a new address, scan the QR code again. To avoid that, change the address in the link to your PC's name, such as `http://my-pc.local:8080/?k=...`, before you add it to the Home Screen. |
| "This phone is not paired" | Scan the QR code again. With autostart on, type `fingertip` to see it. |
| "Another device is using your PC" | Another phone or tab connected, and only one can at a time. Tap the screen to take the PC back. |
| The phone shows "Tap to start" | The iPhone is in Low Power Mode, which stops video from starting on its own. Tap the button, or turn Low Power Mode off. |
| Laggy, or the picture freezes | Move closer to the router, or try its other band (2.4 or 5 GHz) on the PC and the phone. Turn on **Stats for nerds** in Settings to see speed, loss and delay. |
| A yellow dot in the corner | The Wi-Fi is weak, or the PC has lowered the quality to keep the picture smooth. It clears when the link improves. |
| "No video encoder works on this PC" | Update the graphics driver. If it still fails, try `-encoder x264`. |
| Admin prompts or the lock screen ignore touches | Windows blocks simulated input there. See Limits. |

## Limits

- Admin prompts (UAC) and the lock screen can't be controlled yet.
- One phone at a time. A new connection replaces the old one, and the old phone doesn't reconnect until you tap it or open the app again.
- One monitor at a time. `-output` picks which.
- No audio yet. The clipboard syncs text only.

<details>
<summary>Development</summary>

```text
agent/
  main.go              flags, HTTP server, pairing, QR code
  session.go           one phone connection (WebRTC)
  encoder.go           encoder choice, FFmpeg capture, switching, adaptive bitrate
  input_windows.go     mouse and keyboard via SendInput
  inputmath.go         the arithmetic behind it
  monitor_windows.go   where the captured monitor is on the desktop
  clipsync.go          clipboard sync
  static.go            serves the phone page, compressed
  netguard.go          refuses devices outside the PC's network
  awake_windows.go     screen on when a phone connects, -awake
  web/                 the phone app (plain HTML, CSS, JS, no build step)
  cmd/probe/           a fake phone for smoke tests
run.ps1                install what's missing, build and run, autostart
package.ps1            build the portable zip
```

From `agent/`, `go run ./cmd/probe -key <key>` acts as a phone. It checks pairing, video and the control channel. Add `-full` to also check keyframe requests, the bitrate steps and clipboard sync. That run replaces the text on your PC clipboard. Add `-touch` to check where the pointer lands. It moves the cursor for about 5 seconds and never clicks. The key is in `%APPDATA%\Fingertip\config.json`.

[docs/STATUS.md](docs/STATUS.md) has the project status. [docs/phase0-latency-verdict.md](docs/phase0-latency-verdict.md) has the latency tests behind the design.

</details>
