# PROTOTYPE - Phase 0 latency spike (throwaway, do not build on this)

**Question:** can this laptop stream its screen to iPhone Safari over same-Wi-Fi WebRTC at < 80 ms glass-to-glass? Yes -> Safari home-screen web app. No -> native iOS client.

**Run:** `.\run.ps1` (builds `host/`, starts it, prints LAN URLs + QR). Ctrl+C stops it and kills ffmpeg.

**Firewall (Wi-Fi is Public):** allow the Windows prompt for `phase0-host.exe` with "Public networks" ticked, or run as admin:
`New-NetFirewallRule -DisplayName "phase0 spike" -Direction Inbound -Action Allow -Profile Any -Protocol TCP -LocalPort 8080,8443; New-NetFirewallRule -DisplayName "phase0 spike udp" -Direction Inbound -Action Allow -Profile Any -Protocol UDP -LocalPort 8189`
(If you ever clicked Cancel on the prompt, delete the auto-created Block rules for phase0-host.exe in "Windows Defender Firewall with Advanced Security": block wins over allow.)

**Phone test:** 1) laptop: open `http://localhost:8080/clock`, press F11. 2) iPhone: scan the QR / open `http://<laptop-ip>:8080/` in Safari (if no video, try `https://<ip>:8443/` and accept the cert warning). 3) wait for "clock offset" to show a value. 4) screenshot several times; latency = green clock - streamed clock; take the median. Note the stats panel (jitterbuf, fps, dropped).

## Verdict
Run 1 (2026-12-18, iPhone Safari over plain http, 2560x1440 @ 12 Mbit/s CBR, GOP 120):

| Shot | Phone (green) | Streamed | Delay |
|---|---|---|---|
| 1 | 34.327 | 34.156 | 171 ms |
| 2 | 38.248 | 38.081 | 167 ms |
| 5 | 40.818 | 40.649 | 169 ms |
| 4 | 42.119 | 41.094 | 1025 ms (frozen) |
| 3 | 43.288 | 41.140 | 2148 ms (frozen) |

- Safari works over plain http (secure=false) and decodes 1440p H.264. No native app or HTTPS needed.
- While video flows, the delay is a steady **~170 ms**: jitter buffer ~60–100 ms, decode ~10–16 ms, plus capture, encode and network.
- The Wi-Fi link is struggling: ~2.5k packets lost, received bitrate 1.5–4 Mbit/s against 12 sent, ICE RTT 10–545 ms, 25–29 freezes.
- The freezes last until the next keyframe because the host ignores the phone's keyframe requests (PLI).

Run 2 (2026-12-18, phone moved to 5 GHz, 2560x1440 @ 8M CBR, 1-frame VBV, intra refresh every 30 frames):

| Shot | Phone (green) | Streamed | Delay |
|---|---|---|---|
| 1 | 17.263 | 17.193 | 70 ms |
| 2 | 19.900 | 19.835 | 65 ms |
| 3 | 21.886 | 21.831 | 55 ms |
| 4 | 24.138 | 24.089 | 49 ms |
| 5 | 26.491 | 26.440 | 51 ms |
| 6 | 27.976 | 27.911 | 65 ms |
| 7 | 28.960 | 28.894 | 66 ms |

- **Median 65 ms, range 49–70 ms.** Under the 80 ms target.
- 59–61 fps, 0 lost, 0 dropped, 0 freezes, 0 PLI. Jitter buffer 28–42 ms, decode ~9 ms, ICE RTT 4–6 ms, received ~5.2 Mbit/s.
- Caveat: the test screen was a mostly static clock. Busy content (scrolling, video) needs more bits, so re-check during Phase 1.

## VERDICT (answered)
**Yes.** iPhone Safari + WebRTC over same-Wi-Fi works at 1440p60 with ~65 ms glass-to-glass when both devices are on 5 GHz. **The product ships as a Safari home-screen web app; no native iOS app or Mac is needed.**
Settings to carry into the real build: NVENC p1/ull, CBR, ~1-frame VBV, intra refresh, FLV framing (no extra frame of delay), single UDP mux port, plain-http signaling. The phone must be on 5 GHz: on 2.4 GHz we saw ~170 ms plus freezes.

(Run 1 decision, now superseded:) the Safari approach works but needs tuning before it meets the 80 ms target. Run 2: drop to about 1080p or lower at 4–6 Mbit/s, answer PLI with an IDR, use a shorter GOP or intra-refresh, check the Wi-Fi band (5 GHz), then measure again.
