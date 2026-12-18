# Fingertip: status and handoff

_Last updated 2026-12-18._ Read this first when you pick up the project.

## The goal
The user's iPhone controls this Windows 11 laptop (Lenovo Legion 82JU, RTX 3060 Laptop GPU) over home Wi-Fi. The laptop screen is mirrored on the phone and touches act on the laptop. General desktop use, **1440p only** (don't propose lower-resolution tests). The user has **no Mac**, so there's no native iOS app. The phone side is a Safari home-screen web app.

## Decisions settled
- **Phase 0 (prototype on branch `prototype/phase0-latency`, verdict in `docs/phase0-latency-verdict.md`):** Safari + WebRTC gives **~65 ms median glass-to-glass at 1440p60**, with 0 loss and 0 freezes on 5 GHz. On 2.4 GHz it was ~170 ms plus freezes. **The phone must be on 5 GHz.**
- **Stack:**
  - Go agent (`agent/`) using Pion WebRTC.
  - FFmpeg `ddagrab` → `h264_nvenc`: p1/ull, CBR, constrained baseline, VBV of one frame (auto-sized from `-bitrate`), intra refresh every 30 frames, `dup_frames=0` (a still screen sends nothing). FLV pipe framing, which avoids the extra frame of delay `h264reader` adds.
  - One UDP port (8189) for media. HTTP on 8080 for the page and plain-HTTP signaling (`POST /offer`).
- **Pairing:** a 24-hex key in `%APPDATA%\Fingertip\config.json`. The QR URL carries `?k=`, and the app keeps `k` in the URL so the home-screen icon stays paired. `-new-token` unpairs every phone.
- **Load on the PC (measured):**
  - Idle: 0% CPU, 24 MB RAM.
  - Streaming: ~0.6% CPU and ~150 MB RAM. NVENC ~10–20% busy and +~250 MB VRAM; overall GPU stays near its baseline.
  - The user requires PC load to stay "none to negligible". Keep it that way.

## Done (all on `main`, pushed to the private repo github.com/AY-Karma/Fingertip)
- **Agent:**
  - Capture, encode, WebRTC, and a pairing check on `/offer`.
  - SendInput mouse (relative and absolute, using virtual-desktop coordinates; the process is DPI-aware), wheel and horizontal wheel, keys, combos (`VkKeyScanW` for characters), and Unicode text.
  - Cursor-position feed at 30 Hz. Held keys and buttons are released on disconnect. FFmpeg runs in a job object so it dies with the agent.
  - Single phone at a time: a new connection replaces the old one.
- **Phone app (`agent/web/`):**
  - Trackpad mode: drag moves (with acceleration), tap clicks, hold-then-drag grabs, two-finger tap right-clicks, two-finger scroll with momentum, pinch zooms the view, three-finger tap toggles the keyboard.
  - Touch mode: tap clicks at the spot, drag drags, hold right-clicks.
  - **Zoom mode** toggle: phone-only magnification with pinch, one-finger pan and double-tap 2.5×/fit. Nothing is sent to the PC.
  - Pinch vs scroll is detected by comparing finger spread with finger travel.
  - iOS keyboard via a hidden textarea (beforeinput plus a sentinel fallback).
  - Keys bar: Esc, Tab, sticky Ctrl/Alt/Shift/Win, arrows, Copy, Paste, Undo, Start, Switch app, Desktop, Close app. Del, Home and End were **removed at the user's request**.
  - Compact, semi-transparent toolbar, keys bar and ••• handle.
  - Settings: pointer speed, scroll speed, stats overlay.
  - Auto-reconnect, disconnect while backgrounded, screen wake lock, a "Weak Wi-Fi" warning.
- **Tooling:** `run.ps1` builds and runs. `agent/cmd/probe` is a fake phone used for smoke tests (pairing 401/200, fps, control channel). The README documents the controls and the measured load.

## Pending / not yet verified
1. **On-iPhone testing of Phase 1**: gestures, the iOS keyboard, Zoom mode, the smaller bars. So far only laptop-side probes and `node --check` have been run.
2. **Bitrate:** the default is 8M. The user asked whether it can go higher. 20M was tested on the laptop (60 fps, ~17 Mbit/s, NVENC 10–18%). Next: the user tries `.\run.ps1 -bitrate 20M` on the phone. If there's no Weak Wi-Fi warning and 0% loss, make 20M (or 15M) the default.
3. **Re-check latency with busy content** (scrolling, video). Phase 0 only measured a still clock.
4. **Offered, not yet answered:** auto-hide the toolbar after a few seconds, and auto-close the Keys bar when the user goes back to the screen.
5. **Phase 2:** clipboard sync both ways, audio, monitor switching, adaptive bitrate, tuning from user feedback.
6. **Phase 3:** start with Windows, a Windows service so UAC prompts and the lock screen can be controlled (SendInput is blocked there today), a tray icon with QR / status / unpair, HTTPS for the page plus one-time approval on the PC for a new phone.

## Working notes
- Go and FFmpeg are portable copies under `%LOCALAPPDATA%\phase0-tools\`. The winget Go MSI got stuck on UAC. `run.ps1` finds the tools. FFmpeg 9.1 has `ddagrab` and NVENC intra-refresh.
- The laptop's Wi-Fi profile is **Public**. The user must allow `fingertip.exe` in the firewall prompt with Public ticked.
- Write `go.mod` without a BOM: PowerShell `Set-Content -Encoding utf8` adds one and breaks Go.
- Changes to the web app only need a phone reload. Changes to the agent need a restart (Ctrl+C, then `run.ps1`).
- The user wants fast turnaround, plain-language explanations, and commits plus pushes after each change (commit trailer: `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`). They sometimes call the project "Fingerprint"; it means this folder.
