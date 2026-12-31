# Fingertip: status and handoff

_Last updated 2026-12-19._ Read this first when you pick up the project.

## The goal
The user's iPhone controls this Windows 11 laptop (Lenovo Legion 82JU, RTX 3060 Laptop GPU) over home Wi-Fi. The laptop screen is mirrored on the phone and touches act on the laptop. General desktop use, **1440p only** (don't propose lower-resolution tests). The user has **no Mac**, so there's no native iOS app. The phone side is a Safari home-screen web app.

## Decisions settled
- **Phase 0 (prototype on branch `prototype/phase0-latency`, verdict in `docs/phase0-latency-verdict.md`):** Safari + WebRTC gives **~65 ms median glass-to-glass at 1440p60**, with 0 loss and 0 freezes on 5 GHz. On 2.4 GHz it was ~170 ms plus freezes. (Superseded 2026-12-20: 2.4 GHz is a first-class target, see below.)
- **Stack:**
  - Go agent (`agent/`) using Pion WebRTC.
  - FFmpeg `ddagrab` → `h264_nvenc`: p1/ull, baseline, quality-targeted VBR (`-cq`, `-bitrate` is the ceiling), VBV of one frame, no intra refresh unless `-gop` is set, `dup_frames=0` (a still screen sends nothing). FLV pipe framing, which avoids the extra frame of delay `h264reader` adds.
  - One UDP port (8189) for media. HTTPS on 8443 for the page and signaling (`POST /offer`). HTTP on 8080 only serves `setup.html` and the certificate.
- **HTTPS and pairing (2026-12-30, replaces the key in the QR link):**
  - `cert.go`: the PC is its own certificate authority (`%APPDATA%\Fingertip\authority.json`, key encrypted with DPAPI), limited by name constraints to private IPv4 ranges and `.local`. It signs a certificate for the current addresses. The phone installs the authority once; Home Screen apps can't be relied on to click past a warning.
  - `pairing.go`: `POST /pair` makes the PC ask (`askAtPC`, a Windows message box, default No, 2 minutes) and show the same 4-digit code as the phone. After Yes the phone picks up its own key once. `devices.json` keeps only hashes. One question at a time, with a growing pause after each No. A pairing lasts 14 days from the Yes (`pairedFor`), however often it is used; an open connection is not cut off.
  - The key is in the phone's localStorage, never in a URL. A Home Screen app has its own storage, so pairing is done from the icon. The old `config.json` key is no longer used.
  - Checked on the PC with OpenSSL, a headless browser and the probe. On the iPhone, installing the certificate, pairing and streaming worked on 2026-12-31. The 14-day expiry was only checked on the PC.
- **Load on the PC (measured):**
  - Idle: 0% CPU, 24 MB RAM.
  - Streaming to the iPhone (2026-12-19, 6 x 12 s): ~0.85% CPU and ~165 MB RAM. Idle: 0% CPU, 20–60 MB RAM. NVENC ~10–20% busy and +~250 MB VRAM; overall GPU stays near its baseline.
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
  - Settings: pointer speed, scroll speed, and "Stats for nerds" (`nerdStats`): a panel under the iPhone's clock, made once a second from the numbers `report()` collects anyway. Off, it does nothing. On, it cost under 1 ms of work per second in Edge.
  - Auto-reconnect, disconnect while backgrounded, screen wake lock, a "Weak Wi-Fi" warning (a small yellow dot in the top-right corner; touches pass through it and the status chip).
- **Reliability (Phase 2, `agent/encoder.go`):**
  - FFmpeg can't change bitrate while running. So a new FFmpeg is started next to the live one, and the agent switches on its first frame (the IDR) and kills the old one ("make before break"). The measured gap is ≤ 44 ms, and a new encoder's first frame takes ~0.5 s.
  - PLI/FIR from the phone is answered with a keyframe at most once a second (see "Keyframe on demand" below). Without it libwebrtc freezes for good after unrecoverable loss. The phone also sends `kf` if packets arrive but nothing decodes for 2 s.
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

- **Always ready (2026-12-19):** `fingertip autostart on|off`. A per-user scheduled task "Fingertip" runs `fingertip-hidden.exe fingertip.exe -background` (`agent/cmd/hidden`; until 2026-12-30 it was `conhost --headless`, whose hidden window could show up in Alt+Tab) and checks every minute, so it also recovers from a crash. It logs to `%APPDATA%\Fingertip\agent.log`. On for the user's PC. `awake_windows.go` nudges the mouse on connect to turn the screen on. **Fingertip must not change when the PC sleeps unless the user asks** (user's rule): `-awake` is off by default, and when set keeps the PC awake while plugged in or connected. `rtcAPI` rebinds the media socket when the PC's addresses change. `karma.local` works from the iPhone.
- **Own network only (2026-12-19):** `netguard.go` drops TCP connections whose source isn't loopback, link-local or in one of the PC's own subnets (IPv6: same /64), before reading them. Needed because the PC has public IPv6 addresses and the firewall rule allows any remote. Tests in `netguard_test.go`. Not tried from a real outside device.
- **Lighter and faster (2026-12-19, five rounds). Rule from the user: no change may make it slower, laggier, less sharp or less reliable.** Measured on this laptop with fixed recordings and a fake phone, **not yet on the iPhone**.
  - **Quality target instead of constant bitrate** (`encCfg.quality`): scrolling 20.1 → 9.3 Mbit/s, typing 17.6 → under 0.1, video still at the 20 ceiling. SSIM is equal or better than before in brightness and colour, from 20M down to 1.6M. The colour offset (`-qp_cb_offset`) matters: without it coloured text got softer. Trade-off: the first frame of a whole new screen is bigger (about 340 KB instead of 160 KB), but it's sharp at once instead of after about half a second. AMF and QSV still use constant bitrate (no hardware to test on).
  - **Keyframe on demand** (`askKeyframe`, NVENC and x264): a `setpts` command typed into FFmpeg's stdin jumps the stream clock an hour, which trips `-force_key_frames`. Recovery 690 → 111 ms, with no second encoder. A still screen, a failure or another encoder uses make-before-break as before.
  - **Phone page** (`static.go`): pre-compressed with ETags. First open 45 → 17 KB, later opens 0.6 KB. Text on the page is only redrawn when it changes.
  - **Agent:** frames are converted in place, only the two WebRTC interceptors a sender needs are loaded, and memory goes back to Windows 30 s after a session (70 → 51 MB). The exe is 12.5 MB (was 17.9).
  - **Tried and dropped:** drawing the pointer on the phone. FFmpeg sends a frame on every pointer move even with `draw_mouse=0`, so it saves nothing, and the pointer would run ahead of a window being dragged.
  - **Frame timestamps** (`writeFrame`, `TestFrameTimes`): each frame was stamped with the gap before the previous one. After a pause the phone held moving frames too long. A model of libwebrtc's timing puts it at about 186 → 24 ms when scrolling after typing; measure it on the iPhone.
  - **Rate control** counts loss over at least 300 packets, so a few lost packets on a nearly still screen no longer lower the quality.
  - **First picture** comes about 40 ms sooner (533 → 494 ms): the encoder starts before the handshake.
  - **Phone:** the first move in a screen frame goes out at once, pending moves go before a button press, and a request to a sleeping PC gives up after 8 s. **Keep the 150 ms wait before the offer:** without it the iPhone's one test took 2 s to connect (about 40 earlier connections took under 1 s).
  - **Autostart ran below normal priority** (the task scheduler's default, 7), so a busy PC could make the picture stutter. It's 4, normal, now. `run.ps1` also builds next to the running copy, so a failed build doesn't leave the user without one.
  - **Known cost:** frame sizes vary more now, so in constant motion the browser buffers more: 20–26 ms against 12–14 (Edge, simulated 120 Mbit/s). **Next to try on the iPhone:** WebRTC's playout-delay header at 20 ms, which brought it to 11 ms in the same test, with about 1% fewer frames at 1% loss. Not added yet.
- **First picture on a still screen:** Windows gives a new capture no frame until something on the screen changes, so an iPhone once waited 4.9 s. `nudgeUntilFirstFrame` moves the mouse 1 px and back until the first frame is there. This also covers quality steps and keyframes on a still screen.
- **Screen on/off** (the monitor button in the toolbar, remembered on the phone): off kills FFmpeg and the cursor feed (`setScreen`), while input, keys and clipboard keep working. The `X-Screen: off` header on `/offer` keeps capture from starting at all on a reconnect. Check it with `probe -screen`. Not tried on the iPhone yet.
- **Pointer without waiting** (`pointer.go`, `out` in `app.js`): moves and scrolling go as running totals over a second data channel, `ptr` (unordered, no resends). Clicks and keys stay on `ctl`, and later moves wait for them. Simulated with Pion on both ends, 2% loss: longest pointer freeze 1016 → 53 ms, p99 876 → 20 ms. It can't fix a slow link: on 2026-12-20 the laptop's own Wi-Fi was at -71 dBm and 4–34 Mbit/s on battery, with router pings up to 700 ms. `wlan_intf_opcode_media_streaming_mode` and the battery Wi-Fi power setting made no clear difference there.
- **2.4 GHz is as important as 5 GHz (user, 2026-12-20).** At the user's desk 2.4 GHz moves ~43/36 Mbit/s (link 287), 5 GHz ~7/3 (link 8.5, -71 dBm). What was done:
  - **Wi-Fi priority** (`wifi_windows.go`): packets to the phone are marked as video through qWAVE. DNS pings to the router on 2.4 GHz, 3 rounds without load: p99 212/388/330 ms unmarked, 60/76/61 ms marked. No clear difference with the link flooded at 60 Mbit/s.
  - **First step fits the PC's link** (`linkRung`), so a connection doesn't begin by filling the router's queue.
  - **Rate control:** delay only counts when the stream really loads the link, one spike isn't enough, and a full link drops straight below what arrives (it took 9 s on 2026-12-20). Pings use the `ptr` channel, so a lost packet isn't seen as delay.
  - Not yet measured on the iPhone.
- **PC volume (2026-12-29):** the speaker button in the toolbar opens a slider and Mute (`volume.go`, `volume_windows.go`, Core Audio). The user asked for the phone's side buttons, but iOS gives web apps no event for them, and page volume is read-only. That would need a native app. The phone polls once a second only while the slider is open. Check it with `probe -volume`. Not tried on the iPhone yet.
- **Serious-bug review (2026-12-30):** one UDP packet over 8 KB from any device on the network closed the media socket for good, so no phone could connect until a restart (`mediaConn` in `wifi_windows.go`, test in `wifi_test.go`). Also updated `golang.org/x/net` (GO-2026-5942, a crash while parsing DNS packets), and fixed a mouse button left down when two fingers landed during a drag, large keyboard pastes being lost, and a broken picture after a handshake over 4 s. The last three are not tried on the iPhone. `go test -race` needs a 64-bit gcc, which this PC lacks.
- **Steadier on bad Wi-Fi (2026-12-31).** Found in the user's log and with a simulated link (headless Edge, a generated 1440p60 picture, UDP delayed, dropped or cut off). Ideas partly from merged pull requests of pingdotgg/t3code (28487, 47794, 48468, 64536). **Not measured on the iPhone.**
  - **Still screen:** a browser asks for a keyframe when no frame came for 3 s. Each time the agent started a new encoder and sent the whole screen. `answerPLI` ignores it when the phone reports (`ts`) that it shows the last frame sent. In 20 s: 7 whole pictures and 11.3 MB -> 1 and 1.6 MB.
  - **End of the last frame lost:** `closeTail` sends an empty packet 50 ms after the last frame, so the browser notices the loss and asks for it again.
  - **Short gap in the Wi-Fi:** the connection is kept (`rideOut` in `app.js`; the agent closes on "failed", about 9 s, no longer on "disconnected"). Picture back after a 4 s gap: 8.1 -> 4.1 s; after 7 s: 7.8 -> 7.1 s. Keys and buttons are released at "disconnected", and new clicks are dropped while disconnected.
  - **Rate control:** a gap (`gap`: nothing arrives at all) is waited out; before, 2 s without Wi-Fi took the quality from 20 to 2.4-3.6 Mbit/s. A full buffer alone no longer lowers it either.
  - **Connecting:** a first retry after 250 ms, a retry when the phone is back online, a 6 s limit after the answer, data channel resends at least every second.
  - **Tried and dropped:** capping the browser's buffer with the playout-delay header (60 ms on a jittery link: lag p95 79 -> 139 ms, freezes 1 -> 8). This also answers the "next to try" above.
- **Hill climb (2026-12-31).** One change at a time on the simulated link, kept only if it won again and hurt nothing. Not measured on the iPhone.
  - **Kept, Touch mode drags on `ptr`** (`out.point`, `A` in `pointer.go`): at 8% loss, longest freeze 132-203 -> 57 ms, lag p99 75-99 -> 22 ms; the drop spot is still exact, as it goes over `ctl` before the release.
  - **Kept, cursor feed only when zoomed in** in Trackpad mode (`follow`): 37 -> 0-7 packets a second otherwise, while the mouse moves.
  - **Dropped, rate control:** 12 settings climbed over 8 made-up links gained there (9.7 -> 10.0 Mbit/s) but lost on 5 others (9.3 -> 9.0). Jumping straight back after a dip helped repeated dips (9 -> 15) but made other links later. The current settings are close to the best for this design.
  - **Dropped, new keyframe on connecting:** the burst it was for came from the test picture. Real capture has none. (With `-re`, FFmpeg catches up at the start; don't trust the first second of such a test.)
- **Whole-app pass (2026-12-31).** Checked with real touch events in headless Edge at iPhone sizes, **not on the iPhone**.
  - **Encoder:** NVENC preset p2 from 5 Mbit/s down, p1 above. On scrolling text: 5.0 step 5162 -> 4471 kbit/s, SSIM 0.903 -> 0.928; 3.6 step 4157 -> 3352, 0.862 -> 0.897; 1.6 step 2766 -> 1917, 0.752 -> 0.786. p2 takes 1.2 ms more per frame, so it isn't used on good links; p3 and p4 are sharper still but take 3-4 ms more and twice the encoder. `-spatial-aq` made text worse.
  - **Phone keyboard:** the picture moves up so the PC's mouse pointer stays above it (`view.kb`). In landscape the keyboard covered half the picture.
  - **Ctrl, Alt, Shift, Win on the Keys bar** now also work with a click or a drag. Before, they stayed armed out of sight and changed the next key typed.
  - **Paste from phone** reads the clipboard directly (possible since HTTPS); the box is only the fallback.
  - **Arrows** repeat while held. Small buttons take touches a little outside their edge (30 -> 36 px high).
  - **Start with the screen off or still:** the encoder test got no frame and waited 10 s per encoder, and only then the ports were answered (about 40 s; seen live on 2026-12-31). In the background it now runs next to the server, and when a phone is waiting the mouse is nudged so it gets a frame.
- **Tests must stay on loopback with mDNS off** (`perf_test.go`), or every `go test` makes Windows Firewall ask.
- **iPhone Low Power Mode** blocks video autoplay: `#tapStart` asks for one tap.
- **Rate control:** the phone's freeze count only matters together with resends, loss or delay (a still screen also counts as a freeze). Tests in `ratectl_test.go`.

## Pending / not yet verified
0. **The 2026-12-19 lighter version on the real iPhone**: sharpness when switching windows, no yellow dot, reconnects.
0. **With the lid closed, and autostart after a real restart/sign-in:** not tested yet. Connecting while the screen is off passed on 2026-12-19 (screen on 0.3 s after the offer, first frame after 1.0 s).
1. **On-iPhone testing of Phase 1**: gestures, the iOS keyboard, Zoom mode, the smaller bars. So far only laptop-side probes and `node --check` have been run.
2. **Bitrate:** the default is now **20M** (user's call, "for now"; was 8M). On the laptop 20M gave 60 fps, ~17 Mbit/s, NVENC 10–18%. Still to confirm on the phone: no yellow Weak Wi-Fi dot and 0% loss (stats overlay). If it struggles, drop to 15M.
3. **Re-check latency with busy content** (scrolling, video). Phase 0 only measured a still clock.
4. **Needs the phone:** test Chrome on iPhone (QR opens in the default browser), and the Home Screen tip per browser.
5. **README rewrite** (committed): `README.md`, `docs/assets/*.svg` (made by a generator script, not yet in the repo) and `docs/research/readme-patterns.md`. The README uses `<details name=...>` groups as switchable sections and a Mermaid `xychart-beta`; neither has been checked on github.com.
6. **Phase 2 left:** audio, monitor switching, tuning from user feedback. Test the clipboard and adaptive bitrate on the iPhone, ideally once on 2.4 GHz too. Tune the thresholds in `rateCtl.update` if 5 GHz ever steps down for no reason. Possible next upgrades for weak links: packet pacing, and Wi-Fi adapter power-saving off on the laptop.
7. **Phase 3:** a Windows service so UAC prompts and the lock screen can be controlled (SendInput is blocked there today), a tray icon with QR / status / unpair.

## Working notes
- Go and FFmpeg are portable copies under `%LOCALAPPDATA%\phase0-tools\`. The winget Go MSI got stuck on UAC. `run.ps1` finds the tools. FFmpeg 9.1 has `ddagrab` and NVENC intra-refresh.
- The laptop's Wi-Fi profile is **Public**. The user must allow `fingertip.exe` in the firewall prompt with Public ticked.
- Write `go.mod` without a BOM: PowerShell `Set-Content -Encoding utf8` adds one and breaks Go.
- The web app is embedded in the binary (`go:embed web`), so any change, web or agent, needs a restart (Ctrl+C, then `run.ps1`, which rebuilds). The phone app then reloads itself (X-Build check).
- The user wants fast turnaround, plain-language explanations, and **no commits or pushes unless they ask** (they said "Don't commit anything"; commit trailer when they do: `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`). They sometimes call the project "Fingerprint"; it means this folder.
