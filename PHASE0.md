# PROTOTYPE - Phase 0 latency spike (throwaway, do not build on this)

**Question:** can this laptop stream its screen to iPhone Safari over same-Wi-Fi WebRTC at < 80 ms glass-to-glass? Yes -> Safari home-screen web app. No -> native iOS client.

**Run:** `.\run.ps1` (builds `host/`, starts it, prints LAN URLs + QR). Ctrl+C stops it and kills ffmpeg.

**Firewall (Wi-Fi is Public):** allow the Windows prompt for `phase0-host.exe` with "Public networks" ticked, or run as admin:
`New-NetFirewallRule -DisplayName "phase0 spike" -Direction Inbound -Action Allow -Profile Any -Protocol TCP -LocalPort 8080,8443; New-NetFirewallRule -DisplayName "phase0 spike udp" -Direction Inbound -Action Allow -Profile Any -Protocol UDP -LocalPort 8189`
(If you ever clicked Cancel on the prompt, delete the auto-created Block rules for phase0-host.exe in "Windows Defender Firewall with Advanced Security": block wins over allow.)

**Phone test:** 1) laptop: open `http://localhost:8080/clock`, press F11. 2) iPhone: scan the QR / open `http://<laptop-ip>:8080/` in Safari (if no video, try `https://<ip>:8443/` and accept the cert warning). 3) wait for "clock offset" to show a value. 4) screenshot several times; latency = green clock - streamed clock; take the median. Note the stats panel (jitterbuf, fps, dropped).

## Verdict
_(fill in after the phone test: median latency, jitterbuf, fps, feel of tap-to-click, decision)_
