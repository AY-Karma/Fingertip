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
  - Edges: the picture is fitted inside the iPhone safe area (away from the home bar / notch), touches within 6 pt of the picture's edge or on the black bars snap to the PC's edge pixel, `touchcancel` (iOS edge swipe) never clicks, and the view doesn't follow the cursor in Touch mode. The ••• handle sits in the right black bar in landscape so it doesn't cover the tray/clock.
  - **Zoom mode** toggle: phone-only magnification with pinch, one-finger pan and double-tap 2.5×/fit. Nothing is sent to the PC.
  - Pinch vs scroll is detected by comparing finger spread with finger travel.
  - iOS keyboard via a hidden textarea (beforeinput plus a sentinel fallback).
  - Keys bar: Esc, Tab, sticky Ctrl/Alt/Shift/Win, arrows, Copy, Paste, Undo, Start, Switch app, Desktop, Close app. Del, Home and End were **removed at the user's request**.
  - Compact, semi-transparent toolbar, keys bar and ••• handle. The toolbar auto-hides after 4 s idle (not while Keys, the keyboard or Settings is open); the Keys bar closes on the next screen touch unless the iOS keyboard is open.
  - Settings: pointer speed, scroll speed, stats overlay.
  - Auto-reconnect, disconnect while backgrounded, screen wake lock, a "Weak Wi-Fi" warning (a small yellow dot in the top-right corner; touches pass through it and the status chip).
- **Reliability (Phase 2, `agent/encoder.go`):**
  - FFmpeg can't change bitrate or force an IDR while running. So a new FFmpeg is started next to the live one, and the agent switches on its first frame (the IDR) and kills the old one ("make before break"). The measured gap is ≤ 44 ms, and a new encoder's first frame takes ~0.5 s.
  - PLI/FIR from the phone triggers this at most once a second. This was a real bug: with intra refresh, NVENC uses an infinite GOP, so libwebrtc froze for good after unrecoverable loss. The phone also sends `kf` if packets arrive but nothing decodes for 2 s.
  - Adaptive bitrate: the phone sends `{t:'q'}` every second with packets, lost, nacks, jitter-buffer ms, max ping RTT (pings every 500 ms), freezes and kbps. `rateCtl` steps down after 2 bad seconds, or 2 steps at once when severe. It steps up after `upWait` clean busy seconds (starts at 6, doubles when a step up fails within 20 s, max 120). Idle seconds don't count. The ladder is fixed at 1440p, with 30 fps on the last step. The step the last connection ended on is remembered.
  - The NACK responder buffer was raised to 4096 packets.
- **Clipboard (`clipsync.go`, `clipboard_windows.go`):**
  - PC → phone: `GetClipboardSequenceNumber` is polled every 400 ms while connected. Changes are sent in 4000-character chunks. What was on the clipboard before connecting is not sent.
  - The phone writes the text at the next touch with `execCommand('copy')`. Safari over http has no `navigator.clipboard`.
  - Phone → PC: Keys → "Paste from iPhone" opens a box. A paste there sends the text, which is set on the clipboard and optionally followed by Ctrl+V. It isn't echoed back to the phone. Text only, 200k characters max.
- **Any Windows PC (`encoder.go` `pickEncoder`):** at startup the agent tries `h264_nvenc`, then `h264_amf`, `h264_qsv` and `libx264`, each with one real ddagrab frame, and keeps the first that works. `-encoder` forces one.
  - AMF has no intra refresh, so it uses a long GOP and relies on keyframes on request.
  - QSV maps the D3D11 frames with `hwmap=derive_device=qsv`.
  - x264 downloads the frames to the CPU and defaults to 30 fps.
  - Tested on this laptop: NVENC picked automatically, and x264 streams, using ~4% CPU on a mostly still screen vs 0.3% with NVENC. AMF and QSV fail cleanly here (no such hardware) and are **untested on real AMD or Intel PCs**.
- **Setup:** `run.ps1` installs missing FFmpeg, and Go when there's no `fingertip.exe` yet, via winget. `package.ps1` builds `dist/Fingertip-windows.zip` (fingertip.exe, ffmpeg.exe and `Start Fingertip.cmd`; about 91 MB; `dist/` is gitignored). The agent looks for `ffmpeg.exe` next to itself first. The unzipped copy was tested and streams.
- **Any phone browser:** the app has no Safari-only code paths. All iOS browsers use WebKit, and `gesturestart` and the wake lock are guarded. The Home Screen tip in Settings is per browser (Safari, Chrome iOS, Firefox and Edge iOS, Android Chrome). The terminal says "opens in your default browser". "Paste from iPhone" was renamed "Paste from phone". **Untested** on Chrome, Edge or Firefox on iPhone, and on Android.
- **Icon:** a fingertip pressing a screen, with blue touch ripples. It's in `agent/web/`: `icon.svg` (tab icon), `favicon-32.png`, `apple-touch-icon.png` (180), and `icon-192.png` / `icon-512.png` for the manifest. They're served from the embedded web folder. `/icon.png` redirects to the Apple icon. It replaces the icon the Go code used to draw. The README's `docs/assets/logo.svg` and hero use the same idea.
- **Background = silent, foreground = instant:**
  - While hidden or locked, the phone runs nothing: no connection, pings, stats timer or retries.
  - On `visibilitychange` hidden and on `pagehide`, it sends `{t:'bye'}` on the data channel plus a `sendBeacon('/bye?k=&s=<session>')` fallback. The agent closes only the named session, so a late beacon can't kill a newer one. The `X-Session` header on `/offer` gives the session id.
  - ICE timeouts are 3 s disconnected, 6 s failed, 1 s keepalive, so a vanished phone is dropped sooner.
  - On `visibilitychange` visible and on `pageshow`, the phone reconnects at once. It sends the offer 150 ms after its first ICE candidate instead of waiting up to 1.5 s for gathering to finish.
  - The agent starts FFmpeg when the offer arrives, in parallel with ICE/DTLS. It holds frames in `pending` until Connected, then flushes them. Probe: first frame out 544 ms after the offer (logged per session).
- **Auto-update of the phone app:** the agent fingerprints the embedded `web/` files (`webBuild`) and sends it as `X-Build` on `/offer`. A page that loaded with a different build reloads itself on reconnect. So after an agent restart the phone needs no manual reload. Pages from before this change still need one manual reload: close the app in the app switcher and reopen it.
- **Tooling:** `run.ps1` builds and runs. `fingertip.cmd` / `fingerprint.cmd` start it from any folder once the repo is on the user PATH (already done). `agent/cmd/probe` is a fake phone used for smoke tests. It checks pairing 401/200, fps and the control channel. With `-full` it also checks a PLI → keyframe, the switch gap, the step-down and clipboard sync both ways (this overwrites the PC clipboard). The README documents the controls and the measured load.

## Pending / not yet verified
1. **On-iPhone testing of Phase 1**: gestures, the iOS keyboard, Zoom mode, the smaller bars. So far only laptop-side probes and `node --check` have been run.
2. **Bitrate:** the default is now **20M** (user's call, "for now"; was 8M). On the laptop 20M gave 60 fps, ~17 Mbit/s, NVENC 10–18%. Still to confirm on the phone: no yellow Weak Wi-Fi dot and 0% loss (stats overlay). If it struggles, drop to 15M.
3. **Re-check latency with busy content** (scrolling, video). Phase 0 only measured a still clock.
4. **Needs the phone:** test Chrome on iPhone (QR opens in the default browser), and the Home Screen tip per browser.
5. **README rewrite** (committed): `README.md`, `docs/assets/*.svg` (made by a generator script, not yet in the repo) and `docs/research/readme-patterns.md`. The README uses `<details name=...>` groups as switchable sections and a Mermaid `xychart-beta`; neither has been checked on github.com.
6. **Phase 2 left:** audio, monitor switching, tuning from user feedback. Test the clipboard and adaptive bitrate on the iPhone, ideally once on 2.4 GHz too. Tune the thresholds in `rateCtl.update` if 5 GHz ever steps down for no reason. Possible next upgrades for weak links: packet pacing, and Wi-Fi adapter power-saving off on the laptop.
7. **Phase 3:** start with Windows, a Windows service so UAC prompts and the lock screen can be controlled (SendInput is blocked there today), a tray icon with QR / status / unpair, HTTPS for the page plus one-time approval on the PC for a new phone.

## Working notes
- Go and FFmpeg are portable copies under `%LOCALAPPDATA%\phase0-tools\`. The winget Go MSI got stuck on UAC. `run.ps1` finds the tools. FFmpeg 9.1 has `ddagrab` and NVENC intra-refresh.
- The laptop's Wi-Fi profile is **Public**. The user must allow `fingertip.exe` in the firewall prompt with Public ticked.
- Write `go.mod` without a BOM: PowerShell `Set-Content -Encoding utf8` adds one and breaks Go.
- The web app is embedded in the binary (`go:embed web`), so any change, web or agent, needs a restart (Ctrl+C, then `run.ps1`, which rebuilds). The phone app then reloads itself (X-Build check).
- The user wants fast turnaround, plain-language explanations, and **no commits or pushes unless they ask** (they said "Don't commit anything"; commit trailer when they do: `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`). They sometimes call the project "Fingerprint"; it means this folder.
