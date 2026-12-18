# Fingertip

Control your Windows PC from your iPhone over home Wi-Fi. The PC screen streams to the phone at 1440p60 with about 65 ms delay, and your touches and typing are sent back as mouse and keyboard input.

There's no App Store app. The phone side is a Safari web app that you add to your Home Screen.

## Run it

```powershell
powershell -ExecutionPolicy Bypass -File .\run.ps1
```

1. A QR code appears in the terminal. Scan it with the iPhone camera.
2. In Safari, tap **Share → Add to Home Screen**. The saved icon is already paired.
3. Keep the phone on the **5 GHz** Wi-Fi network. On 2.4 GHz the delay is about 170 ms and the picture freezes.

The first time it runs, Windows asks about network access for `fingertip.exe`. Allow it, and tick **Public** if your Wi-Fi is marked Public.

## Controls

| Mode | Gesture | Does |
|---|---|---|
| Trackpad | drag one finger | move the mouse (faster swipe = further) |
| | tap | left-click |
| | hold, then drag | grab and drag (windows, files, text selection) |
| | two-finger tap | right-click |
| | two-finger drag | scroll, with momentum |
| | pinch | zoom the picture on the phone (it follows the mouse) |
| | three-finger tap | show/hide the keyboard |
| Touch | tap | click exactly there |
| | drag | drag from there |
| | hold | right-click there |
| Zoom (toggle) | pinch / drag / double-tap | magnify and look around on the phone only. Nothing is sent to the PC. |

**Keys** opens a bar with Esc, Tab, Ctrl, Alt, Shift, Win, the arrow keys, and shortcuts (Copy, Paste, Undo, Start, Switch app, Desktop, Close app). Ctrl, Alt, Shift and Win apply to the next key you press, so Ctrl followed by typing `s` sends Ctrl+S.

## How it works

```
PC (agent/, Go)                                  iPhone (agent/web/, Safari)
 screen ─ ddagrab ─ NVENC H.264 ─ WebRTC (Pion) ──► <video>
 SendInput ◄─────────── data channel "ctl" ◄────── gestures / keyboard
```

- **Capture and encode:** FFmpeg `ddagrab` → `h264_nvenc` (p1/ull, CBR 8 Mbit/s, ~1-frame VBV, intra refresh every 30 frames, so lost packets heal within half a second without keyframe bursts).
- **Network:** one UDP port (8189) for media and HTTP 8080 for the page and signaling.
- **Pairing:** a random key kept in `%APPDATA%\Fingertip\config.json`, required on every connection. Run with `-new-token` to unpair all phones.
- **Phase 0 measurements** that settled this design are in [docs/phase0-latency-verdict.md](docs/phase0-latency-verdict.md). The prototype itself is on the `prototype/phase0-latency` branch.

## Load on the PC

Measured on an RTX 3060 laptop (16 threads) at 1440p:

| | No phone connected | Streaming |
|---|---|---|
| CPU | 0% | ~0.6% of the machine |
| RAM | ~24 MB | ~150 MB |
| GPU | none | NVENC (a separate encoder chip, not the 3D cores) ~10–20% busy, +~250 MB VRAM |
| Network | none | 0–8 Mbit/s on Wi-Fi only; nothing goes to the internet |
| Disk | none | none |

A still screen sends no frames at all (`dup_frames=0`), and streaming stops while the phone is locked or the app is in the background.

## Limits (for now)

- **Admin prompts (UAC) and the lock screen can't be controlled.** Windows blocks simulated input there. Running the agent as a service is planned for a later phase.
- **One phone at a time.** A new connection replaces the old one.
- **Primary monitor only** (`-output N` picks another).
- **No audio and no clipboard sync yet.**

## Dev

`go run ./cmd/probe -key <key>` (from `agent/`) is a fake phone. It checks pairing, video fps and the control channel.
