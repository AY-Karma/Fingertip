// Fingertip phone client: shows the PC screen and turns touches into mouse
// and keyboard input. Plain JS, no build step; served by the agent.
'use strict';

const $ = (id) => document.getElementById(id);
const video = $('video'), surface = $('surface'), statusEl = $('status'), statsEl = $('stats');

// ---------- settings (per phone) ----------
const store = {
  get(k, d) { try { const v = localStorage.getItem('ft.' + k); return v == null ? d : JSON.parse(v); } catch { return d; } },
  set(k, v) { try { localStorage.setItem('ft.' + k, JSON.stringify(v)); } catch {} },
};
const cfg = {
  mode: store.get('mode', 'trackpad'),
  sens: store.get('sens', 2.2),
  scroll: store.get('scroll', 1.5),
  stats: store.get('stats', false),
};

// ---------- pairing key ----------
// The key comes from the QR code (?k=...). It's kept in the URL too, so
// "Add to Home Screen" saves a link that is already paired.
const pairKey = (() => {
  const u = new URL(location.href);
  let k = u.searchParams.get('k') || store.get('key', '');
  if (k) {
    store.set('key', k);
    if (u.searchParams.get('k') !== k) { u.searchParams.set('k', k); history.replaceState(null, '', u); }
  }
  return k;
})();

// ---------- status chip ----------
let statusText = '', warnText = '';
function setStatus(t) { statusText = t; renderStatus(); }
function renderStatus() {
  const t = statusText || warnText;
  statusEl.hidden = !t;
  statusEl.textContent = t;
  statusEl.classList.toggle('warn', !statusText && !!warnText);
}

// ---------- connection ----------
let pc = null, dc = null, retry = 0, retryTimer = 0, pingTimer = 0, wakeLock = null;
const S = { rtt: null, offset: null, bestRtt: Infinity };

function send(o) { if (dc && dc.readyState === 'open') dc.send(JSON.stringify(o)); }

async function connect() {
  clearTimeout(retryTimer);
  teardown();
  if (!pairKey) { setStatus('Not paired. Scan the QR code shown on your PC.'); return; }
  setStatus(retry ? 'Reconnecting…' : 'Connecting…');
  const myPc = pc = new RTCPeerConnection({ iceServers: [] });
  const tr = myPc.addTransceiver('video', { direction: 'recvonly' });
  try {
    const caps = RTCRtpReceiver.getCapabilities('video').codecs.filter((c) => /h264/i.test(c.mimeType));
    caps.sort((a, b) => (/42e01f/.test(b.sdpFmtpLine) - /42e01f/.test(a.sdpFmtpLine)) ||
      (/packetization-mode=1/.test(b.sdpFmtpLine) - /packetization-mode=1/.test(a.sdpFmtpLine)));
    if (caps.length && tr.setCodecPreferences) tr.setCodecPreferences(caps);
  } catch {}
  dc = myPc.createDataChannel('ctl', { ordered: true });
  dc.onopen = () => {
    ping(); pingTimer = setInterval(ping, 1000);
  };
  dc.onmessage = (e) => {
    const m = JSON.parse(e.data);
    if (m.t === 'cur') view.follow(m.x, m.y);
    else if (m.t === 'pong') {
      const rtt = now() - m.t0;
      S.rtt = rtt;
      if (rtt <= S.bestRtt) { S.bestRtt = rtt; S.offset = m.host - (m.t0 + rtt / 2); }
    }
  };
  myPc.ontrack = (e) => {
    const r = e.receiver;
    try { if ('playoutDelayHint' in r) r.playoutDelayHint = 0; } catch {}
    try { if ('jitterBufferTarget' in r) r.jitterBufferTarget = 0; } catch {}
    video.srcObject = e.streams[0] || new MediaStream([e.track]);
    video.play().catch(() => {});
  };
  myPc.onconnectionstatechange = () => {
    if (myPc !== pc) return;
    const st = myPc.connectionState;
    if (st === 'connected') { retry = 0; setStatus(''); keepAwake(); }
    if (st === 'failed' || st === 'disconnected' || st === 'closed') scheduleRetry();
  };
  try {
    await myPc.setLocalDescription(await myPc.createOffer());
    await new Promise((res) => {
      if (myPc.iceGatheringState === 'complete') return res();
      myPc.addEventListener('icegatheringstatechange', () => myPc.iceGatheringState === 'complete' && res());
      setTimeout(res, 1500);
    });
    const r = await fetch('/offer', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-Pair-Key': pairKey },
      body: JSON.stringify(myPc.localDescription),
    });
    if (r.status === 401) { setStatus('This phone is not paired. Scan the QR code shown on your PC.'); return; }
    if (!r.ok) throw new Error('PC said ' + r.status);
    if (myPc !== pc) return;
    await myPc.setRemoteDescription(await r.json());
  } catch (err) {
    if (myPc === pc) { setStatus("Can't reach your PC. Is Fingertip running, and are you on the same Wi-Fi?"); scheduleRetry(); }
  }
}

function scheduleRetry() {
  clearTimeout(retryTimer);
  if (document.hidden) return;
  const wait = Math.min(5000, 500 * 2 ** retry++);
  if (!statusText) setStatus('Reconnecting…');
  retryTimer = setTimeout(connect, wait);
}

function teardown() {
  clearInterval(pingTimer);
  if (dc && dc.readyState === 'open') { try { dc.send('{"t":"release"}'); } catch {} }
  if (pc) { const old = pc; pc = null; try { old.close(); } catch {} }
  dc = null;
  S.bestRtt = Infinity; S.offset = null;
}

const now = () => performance.timeOrigin + performance.now();
function ping() { send({ t: 'ping', t0: now() }); }

async function keepAwake() {
  try { if ('wakeLock' in navigator && !wakeLock) { wakeLock = await navigator.wakeLock.request('screen'); wakeLock.onrelease = () => (wakeLock = null); } } catch {}
}

// The PC stops capturing while the phone is locked or the app is in the background.
document.addEventListener('visibilitychange', () => {
  if (document.hidden) { clearTimeout(retryTimer); teardown(); }
  else { retry = 0; connect(); }
});

// ---------- connection quality + stats ----------
let prevStats = null;
setInterval(async () => {
  if (!pc || pc.connectionState !== 'connected') { warnText = ''; renderStatus(); statsEl.hidden = true; return; }
  let inb = null, pair = null;
  (await pc.getStats()).forEach((s) => {
    if (s.type === 'inbound-rtp' && s.kind === 'video') inb = s;
    if (s.type === 'candidate-pair' && (s.nominated || s.selected) && s.state === 'succeeded') pair = s;
  });
  if (!inb) return;
  const p = prevStats; prevStats = inb;
  if (!p) return;
  const dt = (inb.timestamp - p.timestamp) / 1000;
  const recv = inb.packetsReceived - p.packetsReceived, lost = Math.max(0, inb.packetsLost - p.packetsLost);
  const lossPct = recv + lost ? (100 * lost) / (recv + lost) : 0;
  const fps = (inb.framesDecoded - p.framesDecoded) / dt;
  const mbps = ((inb.bytesReceived - p.bytesReceived) * 8) / dt / 1e6;
  const de = inb.jitterBufferEmittedCount - p.jitterBufferEmittedCount;
  const jb = de > 0 ? ((inb.jitterBufferDelay - p.jitterBufferDelay) / de) * 1000 : 0;
  const rtt = pair && pair.currentRoundTripTime != null ? pair.currentRoundTripTime * 1000 : S.rtt;
  const weak = lossPct > 2 || (rtt != null && rtt > 40) || jb > 90;
  warnText = weak ? 'Weak Wi-Fi: keep your phone on the 5 GHz network' : '';
  renderStatus();
  statsEl.hidden = !cfg.stats;
  if (cfg.stats) {
    statsEl.textContent =
      `${inb.frameWidth}x${inb.frameHeight}  ${fps.toFixed(0)} fps  ${mbps.toFixed(1)} Mbit/s\n` +
      `buffer ${jb.toFixed(0)} ms  rtt ${rtt == null ? '?' : rtt.toFixed(0)} ms  loss ${lossPct.toFixed(1)}%\n` +
      `zoom ${view.z.toFixed(2)}×  mode ${cfg.mode}`;
  }
}, 2000);

// ---------- view: fit, zoom and pan ----------
const view = {
  z: 1, px: 0, py: 0, cw: 0, ch: 0, cx: 0.5, cy: 0.5,
  layout() {
    const vw = video.videoWidth || 16, vh = video.videoHeight || 9;
    const W = innerWidth, H = innerHeight;
    const s = Math.min(W / vw, H / vh);
    this.cw = vw * s; this.ch = vh * s;
    video.style.width = this.cw + 'px'; video.style.height = this.ch + 'px';
    this.clamp(); this.apply();
  },
  clamp() {
    const W = innerWidth, H = innerHeight, w = this.cw * this.z, h = this.ch * this.z;
    this.px = w <= W ? (W - w) / 2 : Math.min(0, Math.max(W - w, this.px));
    this.py = h <= H ? (H - h) / 2 : Math.min(0, Math.max(H - h, this.py));
  },
  apply() {
    video.style.transform = `translate(${this.px}px, ${this.py}px) scale(${this.z})`;
    $('btnFit').hidden = this.z <= 1.01;
  },
  // screen point -> 0..1 on the PC screen
  toPC(x, y) { return [(x - this.px) / (this.z * this.cw), (y - this.py) / (this.z * this.ch)]; },
  pinch(z0, px0, py0, m0x, m0y, mx, my, scale) {
    const z = Math.min(5, Math.max(1, z0 * scale));
    const nx = (m0x - px0) / z0, ny = (m0y - py0) / z0; // content point under the fingers
    this.z = z; this.px = mx - nx * z; this.py = my - ny * z;
    this.clamp(); this.apply();
  },
  // keep the PC cursor in view while zoomed in
  follow(x, y) {
    this.cx = x; this.cy = y;
    if (this.z <= 1.01 || gesture.pinching || zoomMode) return; // in Zoom mode you steer the view yourself
    const W = innerWidth, H = innerHeight;
    const X = this.px + this.z * x * this.cw, Y = this.py + this.z * y * this.ch;
    const mx = W * 0.22, my = H * 0.22;
    if (X < mx) this.px += mx - X; else if (X > W - mx) this.px -= X - (W - mx);
    if (Y < my) this.py += my - Y; else if (Y > H - my) this.py -= Y - (H - my);
    this.clamp(); this.apply();
  },
  reset() { this.z = 1; this.clamp(); this.apply(); },
};
video.addEventListener('loadedmetadata', () => view.layout());
video.addEventListener('resize', () => view.layout());
addEventListener('resize', () => view.layout());

// ---------- pointer output (batched once per frame) ----------
const out = {
  mx: 0, my: 0, wx: 0, wy: 0, raf: 0,
  move(dx, dy) { this.mx += dx; this.my += dy; this.kick(); },
  wheel(dx, dy) { this.wx += dx; this.wy += dy; this.kick(); },
  kick() { if (!this.raf) this.raf = requestAnimationFrame(() => this.flush()); },
  flush() {
    this.raf = 0;
    const ix = Math.trunc(this.mx), iy = Math.trunc(this.my);
    if (ix || iy) { send({ t: 'mv', dx: ix, dy: iy }); this.mx -= ix; this.my -= iy; }
    const wx = Math.trunc(this.wx), wy = Math.trunc(this.wy);
    if (wx || wy) { send({ t: 'wh', dx: wx, dy: wy }); this.wx -= wx; this.wy -= wy; }
  },
};
function click(b) { send({ t: 'btn', b, d: true }); send({ t: 'btn', b, d: false }); }
function absAt(x, y) { const [nx, ny] = view.toPC(x, y); send({ t: 'abs', x: nx, y: ny }); }

// ---------- gestures ----------
const TAP_MS = 250, TAP_SLOP = 8, HOLD_MS = 450;
const gesture = {
  kind: null,        // 'one' | 'two' | 'three' | 'done' (ignore until all fingers lift)
  pinching: false,
};
let flashTimer = 0;
function flash(t) { setStatus(t); clearTimeout(flashTimer); flashTimer = setTimeout(() => statusText === t && setStatus(''), 1200); }
let g = {};          // per-gesture scratch
let momentum = 0;

function pts(e) { return Array.from(e.touches).map((t) => ({ x: t.clientX, y: t.clientY })); }
const dist = (a, b) => Math.hypot(a.x - b.x, a.y - b.y);
const mid = (a, b) => ({ x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 });

// ---------- Zoom mode: magnify the picture on the phone only ----------
// Nothing is sent to the PC: one finger pans, two fingers pinch-zoom (and pan),
// double-tap toggles between fit and 2.5×.
let zoomMode = false, zg = null, lastViewTap = { t: 0, x: 0, y: 0 };
function setZoomMode(on) {
  zoomMode = on;
  $('btnZoom').classList.toggle('on', on);
  flash(on ? 'Zoom mode: pinch, drag to look around. Your PC is not touched.' : 'Zoom mode off: touches control the PC again');
}
function zoomTouch(type, e) {
  const p = pts(e), t = performance.now();
  if (type === 'start') {
    if (p.length >= 2) {
      const m = mid(p[0], p[1]);
      zg = { two: true, d0: dist(p[0], p[1]), m0: m, z0: view.z, px0: view.px, py0: view.py };
    } else if (!zg || !zg.two) zg = { two: false, lx: p[0].x, ly: p[0].y, x0: p[0].x, y0: p[0].y, t0: t, moved: false };
  } else if (type === 'move' && zg) {
    if (zg.two && p.length >= 2) {
      const m = mid(p[0], p[1]);
      view.pinch(zg.z0, zg.px0, zg.py0, zg.m0.x, zg.m0.y, m.x, m.y, dist(p[0], p[1]) / zg.d0);
    } else if (!zg.two && p.length === 1) {
      view.px += p[0].x - zg.lx; view.py += p[0].y - zg.ly;
      zg.lx = p[0].x; zg.ly = p[0].y;
      if (Math.hypot(p[0].x - zg.x0, p[0].y - zg.y0) > TAP_SLOP) zg.moved = true;
      view.clamp(); view.apply();
    }
  } else if (type === 'end' && e.touches.length === 0 && zg) {
    if (!zg.two && !zg.moved && t - zg.t0 < TAP_MS) { // double-tap: zoom in there, or back to fit
      if (t - lastViewTap.t < 320 && Math.hypot(zg.x0 - lastViewTap.x, zg.y0 - lastViewTap.y) < 40) {
        if (view.z > 1.05) view.reset();
        else view.pinch(view.z, view.px, view.py, zg.x0, zg.y0, zg.x0, zg.y0, 2.5 / view.z);
        lastViewTap = { t: 0, x: 0, y: 0 };
      } else lastViewTap = { t, x: zg.x0, y: zg.y0 };
    }
    zg = null;
  }
}

surface.addEventListener('touchstart', (e) => {
  e.preventDefault();
  cancelAnimationFrame(momentum); momentum = 0;
  if (zoomMode) return zoomTouch('start', e);
  const p = pts(e), t = performance.now();
  if (p.length === 1 && !gesture.kind) {
    gesture.kind = 'one';
    g = { t0: t, x0: p[0].x, y0: p[0].y, lx: p[0].x, ly: p[0].y, lt: t, moved: false, dragging: false };
    const mine = g;
    g.hold = setTimeout(() => {
      if (g !== mine || g.moved || gesture.kind !== 'one') return;
      if (cfg.mode === 'touch') { absAt(g.x0, g.y0); click('r'); gesture.kind = 'done'; } // hold = right-click
      else { g.dragging = true; send({ t: 'btn', b: 'l', d: true }); flash('Dragging: lift to drop'); } // hold = grab
    }, HOLD_MS);
  } else if (p.length === 2 && (gesture.kind === 'one' || !gesture.kind)) {
    if (gesture.kind === 'one') { clearTimeout(g.hold); if (g.dragging) send({ t: 'btn', b: 'l', d: false }); }
    gesture.kind = 'two';
    const m = mid(p[0], p[1]);
    g = { t0: t, d0: dist(p[0], p[1]), m0: m, lm: m, lt: t, moved: false, mode: null,
      z0: view.z, px0: view.px, py0: view.py, vx: 0, vy: 0 };
  } else if (p.length === 3) {
    gesture.kind = 'three';
    g = { t0: t };
  }
}, { passive: false });

surface.addEventListener('touchmove', (e) => {
  e.preventDefault();
  if (zoomMode) return zoomTouch('move', e);
  const p = pts(e), t = performance.now();
  if (gesture.kind === 'one' && p.length === 1) {
    const dx = p[0].x - g.lx, dy = p[0].y - g.ly, dt = Math.max(1, t - g.lt);
    if (!g.moved && Math.hypot(p[0].x - g.x0, p[0].y - g.y0) > TAP_SLOP) { g.moved = true; clearTimeout(g.hold); }
    g.lx = p[0].x; g.ly = p[0].y; g.lt = t;
    if (!g.moved) return;
    if (cfg.mode === 'trackpad') {
      const speed = Math.hypot(dx, dy) / dt; // points per ms
      const gain = (cfg.sens * (1 + 1.6 * Math.min(2.5, Math.max(0, speed - 0.15)))) / Math.sqrt(view.z);
      out.move(dx * gain, dy * gain);
    } else {
      if (!g.dragging) { g.dragging = true; absAt(g.x0, g.y0); send({ t: 'btn', b: 'l', d: true }); }
      absAt(p[0].x, p[0].y);
    }
  } else if (gesture.kind === 'two' && p.length === 2) {
    const m = mid(p[0], p[1]), d = dist(p[0], p[1]);
    if (!g.mode) { // fingers spreading/closing = zoom the phone view; moving together = scroll the PC
      const spread = Math.abs(d - g.d0), travel = Math.hypot(m.x - g.m0.x, m.y - g.m0.y);
      if (spread > 16 && spread > travel * 0.8) g.mode = 'pinch';
      else if (travel > 14 && spread < travel * 0.5) g.mode = 'scroll';
    }
    if (g.mode) g.moved = true;
    if (g.mode === 'pinch') {
      gesture.pinching = true;
      view.pinch(g.z0, g.px0, g.py0, g.m0.x, g.m0.y, m.x, m.y, d / g.d0);
    } else if (g.mode === 'scroll') {
      const dx = m.x - g.lm.x, dy = m.y - g.lm.y, dt = Math.max(1, t - g.lt);
      const k = 3 * cfg.scroll;
      out.wheel(-dx * k, dy * k); // natural scrolling: content follows the fingers
      g.vx = 0.7 * g.vx + 0.3 * (dx / dt); g.vy = 0.7 * g.vy + 0.3 * (dy / dt);
    }
    g.lm = m; g.lt = t;
  }
}, { passive: false });

function onEnd(e) {
  e.preventDefault();
  if (zoomMode) return zoomTouch('end', e);
  const t = performance.now();
  if (e.touches.length > 0) return; // wait until every finger is up
  const kind = gesture.kind;
  gesture.kind = null; gesture.pinching = false;
  if (kind === 'one') {
    clearTimeout(g.hold);
    if (g.dragging) { send({ t: 'btn', b: 'l', d: false }); return; }
    if (!g.moved && t - g.t0 < (cfg.mode === 'touch' ? HOLD_MS : TAP_MS)) {
      if (cfg.mode === 'touch') absAt(g.x0, g.y0);
      click('l');
    }
  } else if (kind === 'two') {
    if (!g.moved && t - g.t0 < 350) click('r');
    else if (g.mode === 'scroll') glide(g.vx, g.vy);
  } else if (kind === 'three') {
    if (t - g.t0 < 400) toggleKeyboard();
  }
}
surface.addEventListener('touchend', onEnd, { passive: false });
surface.addEventListener('touchcancel', onEnd, { passive: false });
document.addEventListener('gesturestart', (e) => e.preventDefault()); // block Safari page zoom

// Momentum after a two-finger flick, like a real trackpad.
function glide(vx, vy) {
  if (Math.hypot(vx, vy) < 0.25) return;
  let last = performance.now();
  const k = 3 * cfg.scroll;
  const step = (t) => {
    const dt = Math.min(32, t - last); last = t;
    vx *= Math.pow(0.95, dt / 16); vy *= Math.pow(0.95, dt / 16);
    out.wheel(-vx * dt * k, vy * dt * k);
    momentum = Math.hypot(vx, vy) > 0.02 ? requestAnimationFrame(step) : 0;
  };
  momentum = requestAnimationFrame(step);
}

// ---------- keyboard ----------
const VK = { Backspace: 8, Tab: 9, Enter: 13, Shift: 16, Ctrl: 17, Alt: 18, Esc: 27, PgUp: 33, PgDn: 34, End: 35, Home: 36,
  Left: 37, Up: 38, Right: 39, Down: 40, Del: 46, Win: 91, F4: 115 };
const kbd = $('kbd');
const SENTINEL = '  '; // lets Backspace work even when "empty"
kbd.value = SENTINEL;
const mods = new Set(); // one-shot modifiers armed from the keys bar

function modList() { return [...mods].map((m) => VK[m]); }
function clearMods() { mods.clear(); document.querySelectorAll('#keys .mod').forEach((b) => b.classList.remove('armed')); }
function pressKey(vk) { send({ t: 'combo', mods: modList(), vk }); clearMods(); }
function typeChars(s) {
  if (!s) return;
  if (mods.size) { for (const ch of s) send({ t: 'combo', mods: modList(), s: ch }); clearMods(); }
  else send({ t: 'txt', s });
}

kbd.addEventListener('beforeinput', (e) => {
  switch (e.inputType) {
    case 'insertText': e.preventDefault(); typeChars(e.data); break;
    case 'insertLineBreak': case 'insertParagraph': e.preventDefault(); pressKey(VK.Enter); break;
    case 'deleteContentBackward': e.preventDefault(); pressKey(VK.Backspace); break;
    case 'deleteWordBackward': e.preventDefault(); send({ t: 'combo', mods: [VK.Ctrl], vk: VK.Backspace }); break;
    case 'insertFromPaste': e.preventDefault(); typeChars(e.dataTransfer ? e.dataTransfer.getData('text/plain') : e.data); break;
    // anything else (e.g. composition keyboards) is handled by the 'input' fallback below
  }
});
kbd.addEventListener('input', () => { // fallback: diff against the sentinel
  const v = kbd.value;
  if (v === SENTINEL) return;
  if (v.startsWith(SENTINEL)) typeChars(v.slice(SENTINEL.length));
  else if (v.length < SENTINEL.length) for (let i = 0; i < SENTINEL.length - v.length; i++) pressKey(VK.Backspace);
  kbd.value = SENTINEL;
});
kbd.addEventListener('keydown', (e) => { // hardware keyboards: keys that don't produce text
  const map = { ArrowLeft: VK.Left, ArrowRight: VK.Right, ArrowUp: VK.Up, ArrowDown: VK.Down, Escape: VK.Esc,
    Tab: VK.Tab, Delete: VK.Del, Home: VK.Home, End: VK.End, PageUp: VK.PgUp, PageDown: VK.PgDn };
  const vk = map[e.key];
  const hwMods = [e.ctrlKey && VK.Ctrl, e.altKey && VK.Alt, e.metaKey && VK.Ctrl, e.shiftKey && VK.Shift].filter(Boolean);
  if (vk) { e.preventDefault(); send({ t: 'combo', mods: [...hwMods, ...modList()], vk }); clearMods(); }
  else if ((e.ctrlKey || e.metaKey || e.altKey) && e.key.length === 1) { // Cmd+C on an iPad keyboard = Ctrl+C
    e.preventDefault(); send({ t: 'combo', mods: hwMods, s: e.key.toLowerCase() });
  }
});

let kbdOpen = false;
function toggleKeyboard() {
  if (kbdOpen) { kbd.blur(); return; }
  kbd.focus({ preventScroll: true });
}
kbd.addEventListener('focus', () => { kbdOpen = true; $('btnKbd').classList.add('on'); showKeys(true); });
kbd.addEventListener('blur', () => { kbdOpen = false; $('btnKbd').classList.remove('on'); placeKeys(); });

// Keep the extra-keys bar sitting just above the iOS keyboard.
function placeKeys() {
  const keys = $('keys'), vv = window.visualViewport;
  if (kbdOpen && vv) {
    const covered = innerHeight - vv.height - vv.offsetTop;
    keys.style.bottom = Math.max(6, covered + 6) + 'px';
  } else keys.style.bottom = '';
}
if (window.visualViewport) { visualViewport.addEventListener('resize', placeKeys); visualViewport.addEventListener('scroll', placeKeys); }

// Extra keys + common shortcuts.
const KEY_BAR = [
  ['Esc', () => pressKey(VK.Esc)], ['Tab', () => pressKey(VK.Tab)],
  ['Ctrl', 'mod'], ['Alt', 'mod'], ['Shift', 'mod'], ['Win', 'mod'],
  ['←', () => pressKey(VK.Left)], ['↑', () => pressKey(VK.Up)], ['↓', () => pressKey(VK.Down)], ['→', () => pressKey(VK.Right)],
  ['Copy', () => send({ t: 'combo', mods: [VK.Ctrl], s: 'c' }), true],
  ['Paste', () => send({ t: 'combo', mods: [VK.Ctrl], s: 'v' })],
  ['Undo', () => send({ t: 'combo', mods: [VK.Ctrl], s: 'z' })],
  ['Start', () => send({ t: 'combo', mods: [], vk: VK.Win })],
  ['Switch app', () => send({ t: 'combo', mods: [VK.Alt], vk: VK.Tab })],
  ['Desktop', () => send({ t: 'combo', mods: [VK.Win], s: 'd' })],
  ['Close app', () => send({ t: 'combo', mods: [VK.Alt], vk: VK.F4 })],
];
for (const [label, act, sep] of KEY_BAR) {
  const b = document.createElement('button');
  b.textContent = label;
  if (sep) b.classList.add('sep');
  if (act === 'mod') {
    b.classList.add('mod');
    b.onclick = () => { if (mods.has(label)) mods.delete(label); else mods.add(label); b.classList.toggle('armed', mods.has(label)); };
  } else b.onclick = act;
  // keep the iOS keyboard open while tapping the bar
  b.addEventListener('pointerdown', (e) => { if (kbdOpen) e.preventDefault(); });
  $('keys').appendChild(b);
}

// ---------- toolbar + settings ----------
function showKeys(on) {
  $('keys').hidden = !on;
  $('btnKeys').classList.toggle('on', on);
  placeKeys();
}
function setMode(m) {
  cfg.mode = m; store.set('mode', m);
  document.querySelectorAll('[data-mode]').forEach((b) => b.classList.toggle('on', b.dataset.mode === m));
}
document.querySelectorAll('[data-mode]').forEach((b) => (b.onclick = () => setMode(b.dataset.mode)));
$('btnKbd').addEventListener('pointerdown', (e) => { if (kbdOpen) e.preventDefault(); });
$('btnKbd').onclick = toggleKeyboard;
$('btnKeys').onclick = () => showKeys($('keys').hidden);
$('btnFit').onclick = () => view.reset();
$('btnZoom').onclick = () => setZoomMode(!zoomMode);
$('handle').onclick = () => $('toolbar').classList.toggle('hidden');

const sheet = $('sheet');
$('btnSettings').onclick = () => {
  $('sens').value = cfg.sens; $('scroll').value = cfg.scroll; $('showStats').checked = cfg.stats;
  $('a2hs').hidden = !!navigator.standalone || matchMedia('(display-mode: standalone)').matches;
  sheet.hidden = false;
};
$('sens').oninput = (e) => { cfg.sens = +e.target.value; store.set('sens', cfg.sens); };
$('scroll').oninput = (e) => { cfg.scroll = +e.target.value; store.set('scroll', cfg.scroll); };
$('showStats').onchange = (e) => { cfg.stats = e.target.checked; store.set('stats', cfg.stats); statsEl.hidden = !cfg.stats; };
$('btnReconnect').onclick = () => { sheet.hidden = true; retry = 0; connect(); };
$('btnClose').onclick = () => (sheet.hidden = true);
sheet.addEventListener('click', (e) => { if (e.target === sheet) sheet.hidden = true; });

setMode(cfg.mode);
view.layout();
connect();
