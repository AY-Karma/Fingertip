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
  screen: store.get('screen', true), // false: input only, the PC sends no picture
};

// ---------- pairing ----------
// This phone's own key. The PC hands it out once, after someone there said yes.
let pairKey = store.get('key', '');
if (location.search) history.replaceState(null, '', '/');
const pairSheet = $('pairSheet'), btnPair = $('btnPair');
let pairing = false;
function needPairing(expired) {
  setStatus('');
  if (pairing || !pairSheet.hidden) return;
  // The Home Screen app doesn't share its key with the browser, so pairing
  // before adding the icon would mean doing it twice.
  const app = navigator.standalone || matchMedia('(display-mode: standalone)').matches;
  $('pairText').innerHTML = expired ? 'For safety, your PC asks again every 14 days. Tap the button, then click Yes on your PC if the codes match.'
    : app ? 'Your PC will ask if this phone may connect.'
    : 'First add Fingertip to your Home Screen: ' + homeScreenSteps() + '. Then open it from there and pair.<br><br>To use it in the browser instead, pair here.';
  btnPair.classList.toggle('primary', !!(app || expired));
  pairSheet.hidden = false;
}
async function pairNow() {
  if (pairing) return;
  pairing = true; btnPair.disabled = true; $('pairCode').hidden = true;
  const say = (t) => { $('pairText').textContent = t; };
  say('Asking your PC…');
  try {
    const r = await fetch('/pair', { method: 'POST', headers: { 'X-Pair-Id': 'new' } });
    if (!r.ok) return say((await r.text()).trim());
    const { id, code } = await r.json();
    $('pairCode').textContent = code; $('pairCode').hidden = false;
    say('Look at your PC. If it shows this code, click Yes there.');
    for (const end = Date.now() + 150000; Date.now() < end;) {
      await new Promise((res) => setTimeout(res, 1000));
      let a;
      try { a = await (await fetch('/pair', { headers: { 'X-Pair-Id': id } })).json(); } catch { continue; } // e.g. locked for a moment
      if (a.state === 'waiting') continue;
      if (a.key) {
        pairKey = a.key; store.set('key', pairKey);
        pairSheet.hidden = true; retry = 0; connect();
        return;
      }
      break;
    }
    say("Your PC didn't allow it. Check that you clicked Yes, then try again.");
  } catch { say("Can't reach your PC. Is Fingertip running, and are you on the same Wi-Fi?"); }
  finally { pairing = false; btnPair.disabled = false; $('pairCode').hidden = true; }
}
btnPair.onclick = pairNow;

// ---------- status chip ----------
let statusText = '', flashText = '', warnText = '', shownStatus = '', flashTimer = 0;
function setStatus(t) { statusText = t; renderStatus(); }
// flash shows a short note over the status, which is still there when it ends.
function flash(t) {
  flashText = t; renderStatus();
  clearTimeout(flashTimer); flashTimer = setTimeout(() => { flashText = ''; renderStatus(); }, 1200);
}
function renderStatus() {
  // A weak-Wi-Fi warning shows only as a small yellow dot in the corner.
  const reduced = cfg.screen && S.rate && S.rate.kbps < S.rate.top / 2; // the PC lowered quality a lot for the Wi-Fi
  const text = flashText || statusText, dot = !text && (!!warnText || reduced);
  const label = dot ? warnText || 'Wi-Fi is limiting quality' : '';
  if (text + '|' + label === shownStatus) return; // runs every second, rarely changes
  shownStatus = text + '|' + label;
  statusEl.hidden = !text && !dot;
  statusEl.textContent = text;
  statusEl.setAttribute('aria-label', label);
  statusEl.classList.toggle('dot', dot);
}

// ---------- connection ----------
let appBuild = null; // the PC's app version this page was loaded with
let pc = null, dc = null, ptrDc = null, retry = 0, retryTimer = 0, pingTimer = 0, statsTimer = 0, wakeLock = null, sessionId = '', offerReq = null;
const S = { rtt: 0, rttMax: 0, pings: [], weak: 0, // pings: when the unanswered ones went out
  rate: null, stuck: 0, since: 0 };

const isOpen = () => !!dc && dc.readyState === 'open';
const ACTS = new Set(['btn', 'key', 'combo', 'txt']); // the PC makes later moves wait for these
function send(o) {
  if (!isOpen()) return;
  // Without a connection a click would wait and land seconds later, on whatever
  // is there by then. Letting go of a button or key is always sent.
  if (ACTS.has(o.t) && o.d !== false && pc.connectionState !== 'connected') return;
  dc.send(JSON.stringify(o));
  if (ACTS.has(o.t)) out.acts++;
}

const OFFER_MS = 8000;
async function connect() {
  clearTimeout(retryTimer); retryTimer = 0;
  teardown();
  if (!pairKey) return needPairing();
  setStatus(retry ? 'Reconnecting…' : 'Connecting…');
  fetch('/ready', { cache: 'no-store' }).catch(() => {}); // opens the secure connection now, so the offer needn't wait for it
  const myPc = pc = new RTCPeerConnection({ iceServers: [] });
  const tr = myPc.addTransceiver('video', { direction: 'recvonly' });
  try {
    const caps = RTCRtpReceiver.getCapabilities('video').codecs.filter((c) => /h264/i.test(c.mimeType));
    caps.sort((a, b) => (/42e01f/.test(b.sdpFmtpLine) - /42e01f/.test(a.sdpFmtpLine)) ||
      (/packetization-mode=1/.test(b.sdpFmtpLine) - /packetization-mode=1/.test(a.sdpFmtpLine)));
    if (caps.length && tr.setCodecPreferences) tr.setCodecPreferences(caps);
  } catch {}
  dc = myPc.createDataChannel('ctl', { ordered: true });
  ptrDc = myPc.createDataChannel('ptr', { ordered: false, maxRetransmits: 0 }); // never waits for a lost packet
  dc.onopen = () => {
    view.wants = false; view.askCursor();
    send({ t: 'screen', d: cfg.screen }); // in case it was switched while connecting
    ping(); pingTimer = setInterval(ping, 500);
    clearInterval(statsTimer); statsTimer = setInterval(report, 1000);
  };
  dc.onmessage = (e) => {
    const m = JSON.parse(e.data);
    if (m.t === 'cur') view.follow(m.x, m.y);
    else if (m.t === 'clip') clipFromPC(m);
    else if (m.t === 'vol') volFromPC(m);
    else if (m.t === 'rate') { S.rate = m; renderStatus(); }
    else if (m.t === 'pong') {
      S.rtt = now() - m.t0; S.pings = S.pings.filter((t) => t > m.t0); S.rttMax = Math.max(S.rttMax, S.rtt);
    }
  };
  ptrDc.onmessage = dc.onmessage; // answers to pings
  myPc.ontrack = (e) => {
    const r = e.receiver;
    try { if ('playoutDelayHint' in r) r.playoutDelayHint = 0; } catch {}
    try { if ('jitterBufferTarget' in r) r.jitterBufferTarget = 0; } catch {}
    video.srcObject = e.streams[0] || new MediaStream([e.track]);
    startVideo();
  };
  myPc.onconnectionstatechange = () => {
    if (myPc !== pc) return;
    const st = myPc.connectionState;
    if (st === 'connected') { clearTimeout(retryTimer); retryTimer = 0; retry = 0; S.since = S.since || now(); setStatus(''); keepAwake(); }
    if (st === 'disconnected') rideOut(myPc);
    if (st === 'failed' || st === 'closed') scheduleRetry();
  };
  try {
    await myPc.setLocalDescription(await myPc.createOffer());
    // The PC is on the same Wi-Fi, so the phone's own local address is all it
    // needs. Go shortly after the first one is known instead of waiting for every
    // network (cellular too) to finish. The short wait collects the phone's other
    // Wi-Fi addresses: without it an iPhone once took 2 s to connect.
    await new Promise((res) => {
      if (myPc.iceGatheringState === 'complete') return res();
      myPc.addEventListener('icegatheringstatechange', () => myPc.iceGatheringState === 'complete' && res());
      myPc.addEventListener('icecandidate', (e) => e.candidate && setTimeout(res, 150));
      setTimeout(res, 1500);
    });
    if (myPc !== pc) return; // left, or connecting again, in the meantime
    // Without a limit, a request to a sleeping PC can hang for a minute.
    const req = offerReq = new AbortController();
    setTimeout(() => req.abort(), OFFER_MS);
    const r = await fetch('/offer', {
      method: 'POST', signal: req.signal,
      headers: { 'Content-Type': 'application/json', 'X-Pair-Key': pairKey, 'X-Screen': cfg.screen ? 'on' : 'off' },
      body: JSON.stringify(myPc.localDescription),
    });
    const problem = r.ok ? '' : (await r.text()).trim();
    if (myPc !== pc) return;
    if (r.status === 401) { pairKey = ''; store.set('key', ''); teardown(); return needPairing(problem === 'pairing expired'); } // the PC forgot this phone, or 14 days are over
    if (problem) { setStatus('Your PC says: ' + problem); scheduleRetry(); return; }
    sessionId = r.headers.get('X-Session') || '';
    // The PC was restarted with a newer phone app: load it.
    const build = r.headers.get('X-Build');
    if (build && appBuild && build !== appBuild) { teardown(true); location.reload(); return; }
    appBuild = appBuild || build;
    await myPc.setRemoteDescription(await r.json());
    // Normally this takes well under a second. The PC gives up without a word.
    setTimeout(() => { if (myPc === pc && ['new', 'connecting'].includes(myPc.connectionState)) scheduleRetry(); }, 6000);
  } catch (err) {
    if (myPc === pc) { setStatus("Can't reach your PC. Is Fingertip running, and are you on the same Wi-Fi?"); scheduleRetry(); }
  }
}

// rideOut waits for a connection that went quiet, usually a short gap in the
// Wi-Fi. If the PC answers again but the old connection doesn't come back with
// it, a new one is made. Until the PC answers, a new one couldn't work either.
async function rideOut(myPc) {
  const lost = () => myPc === pc && myPc.connectionState === 'disconnected';
  const pause = (ms) => new Promise((res) => setTimeout(res, ms));
  setStatus('Reconnecting…');
  while (lost()) {
    const req = new AbortController(), limit = setTimeout(() => req.abort(), 1000);
    let up = false;
    try { up = (await fetch('/ready', { cache: 'no-store', signal: req.signal })).ok; } catch {}
    clearTimeout(limit);
    await pause(up ? 400 : 200);
    if (up && lost()) return connect();
  }
}

function scheduleRetry() {
  clearTimeout(retryTimer); retryTimer = 0;
  if (document.hidden) return;
  const wait = Math.min(5000, 250 * 2 ** retry++);
  if (!statusText) setStatus('Reconnecting…');
  retryTimer = setTimeout(connect, wait);
}

// teardown closes the connection. leaving=true means the app is going to the
// background: tell the PC to stop capturing right away, by the data channel
// and, in case iOS freezes the page before that gets out, by a beacon.
function teardown(leaving = false) {
  clearInterval(pingTimer); clearInterval(statsTimer);
  if (dc && dc.readyState === 'open') { try { dc.send('{"t":"release"}'); if (leaving) dc.send('{"t":"bye"}'); } catch {} }
  if (leaving && pc && sessionId && navigator.sendBeacon) {
    try { navigator.sendBeacon('/bye', JSON.stringify({ k: pairKey, s: sessionId })); } catch {}
  }
  sessionId = '';
  if (offerReq) offerReq.abort();
  if (pc) { const old = pc; pc = null; try { old.close(); } catch {} }
  dc = ptrDc = null; out.reset();
  S.rtt = S.rttMax = S.weak = S.since = 0; S.pings = []; S.rate = null; S.stuck = 0; prevStats = null; speeds.length = 0;
}

const now = () => performance.timeOrigin + performance.now();
// Pings go over the channel that doesn't resend, so a lost packet isn't taken
// for a slow link.
function ping() {
  const t0 = now(), m = { t: 'ping', t0 };
  if (!isOpen()) return;
  S.pings.push(t0);
  if (ptrDc && ptrDc.readyState === 'open') ptrDc.send(JSON.stringify(m)); else send(m);
}
// The longest ping since last asked. On a link that just filled up the answers
// are what's late, so two or more still missing count with their age (one alone
// may just be lost).
function worstRtt() {
  const r = Math.max(S.rttMax || S.rtt, S.pings.length > 1 ? now() - S.pings[0] : 0);
  S.rttMax = 0;
  return r;
}
// The yellow dot needs two bad seconds in a row: Wi-Fi has short spikes.
function warnWeak(bad) {
  S.weak = bad ? S.weak + 1 : 0;
  warnText = S.weak >= 2 ? 'Weak Wi-Fi: move closer to the router, or try its other band (2.4 or 5 GHz)' : '';
}

async function keepAwake() {
  try { if ('wakeLock' in navigator && !wakeLock) { wakeLock = await navigator.wakeLock.request('screen'); wakeLock.onrelease = () => (wakeLock = null); } } catch {}
}

// While the phone is locked or the app is in the background nothing runs: no
// connection, no pings, no timers, and the PC stops capturing. Coming back
// connects again at once.
function leave() { clearTimeout(retryTimer); retryTimer = 0; teardown(true); warnText = ''; statsEl.hidden = true; }
function comeBack() { if (!document.hidden && !pc) { retry = 0; connect(); } }
document.addEventListener('visibilitychange', () => (document.hidden ? leave() : comeBack()));
addEventListener('pagehide', leave);
addEventListener('pageshow', comeBack);
// Wi-Fi is back while waiting for the next try: try now.
addEventListener('online', () => { if (retryTimer && !document.hidden) { retry = 0; connect(); } });

// ---------- connection quality + stats ----------
// Once a second the phone tells the PC what it actually received. The PC uses
// it to lower the bitrate when the Wi-Fi struggles and raise it when it clears.
let prevStats = null, shownStats = '';
const speeds = []; // Mbit/s for each of the last 30 seconds, for the stats graph
function showStatsBox(on) { if (statsEl.hidden === on) statsEl.hidden = !on; }
// The RTP time of the frame on screen, so the PC knows when nothing is missing.
function shownFrame() {
  try { return pc.getReceivers()[0].getSynchronizationSources()[0]?.rtpTimestamp || 0; } catch { return 0; }
}
async function report() {
  if (!pc || pc.connectionState !== 'connected') { warnText = ''; renderStatus(); showStatsBox(false); return; }
  if (!cfg.screen) { warnWeak(worstRtt() > 80); prevStats = null; renderStatus(); showStatsBox(false); return; } // no picture to measure
  const myPc = pc, stats = await myPc.getStats();
  if (myPc !== pc || !cfg.screen) return; // left, reconnected or screen off meanwhile
  let inb = null, pair = null;
  stats.forEach((s) => {
    if (s.type === 'inbound-rtp' && s.kind === 'video') inb = s;
    if (s.type === 'candidate-pair' && (s.nominated || s.selected) && s.state === 'succeeded') pair = s;
  });
  if (!inb) return;
  const p = prevStats; prevStats = inb;
  if (!p) return;
  const dt = (inb.timestamp - p.timestamp) / 1000;
  if (dt <= 0) return;
  const d = (k) => Math.max(0, (inb[k] || 0) - (p[k] || 0));
  const recv = d('packetsReceived'), lost = d('packetsLost');
  const lossPct = recv + lost >= 30 ? (100 * lost) / (recv + lost) : 0; // a nearly still screen sends too few to judge
  const decoded = d('framesDecoded'), fps = decoded / dt;
  const mbps = (d('bytesReceived') * 8) / dt / 1e6;
  const de = d('jitterBufferEmittedCount');
  const jb = de > 0 ? (d('jitterBufferDelay') / de) * 1000 : 0;
  const iceRtt = pair && pair.currentRoundTripTime != null ? pair.currentRoundTripTime * 1000 : null;
  const rtt = worstRtt() || iceRtt || 0;
  send({ t: 'q', q: { pk: recv, ls: lost, nk: d('nackCount'), jb, rtt, fz: d('freezeCount'), kbps: mbps * 1000,
    gap: inb.lastPacketReceivedTimestamp ? Math.max(0, inb.timestamp - inb.lastPacketReceivedTimestamp) : 0, ts: shownFrame() } });
  // Backup for a lost keyframe request: video arriving but nothing decoding.
  S.stuck = recv > 20 && decoded === 0 ? S.stuck + 1 : 0;
  if (S.stuck >= 2) { S.stuck = 0; send({ t: 'kf' }); }
  warnWeak(lossPct > 2 || rtt > 80 || jb > 90);
  renderStatus();
  showStatsBox(cfg.stats);
  if (cfg.stats) {
    const text = nerdStats(inb, stats.get(inb.codecId), { d, decoded, fps, mbps, jb, rtt, lossPct });
    if (text !== shownStats) statsEl.textContent = shownStats = text;
  }
}

// nerdStats words the numbers report() already has, like YouTube's "Stats for
// nerds". It runs only while the panel is on. Browsers leave some numbers out;
// those are skipped.
function nerdStats(inb, codec, { d, decoded, fps, mbps, jb, rtt, lossPct }) {
  const r = S.rate, has = (k) => inb[k] != null, each = (k) => (decoded ? d(k) / decoded : 0);
  const list = (...a) => a.filter(Boolean).join(' · ');
  const top = r ? r.top / 1000 : 20, secs = Math.round((now() - S.since) / 1000);
  speeds.push(mbps);
  if (speeds.length > 30) speeds.shift();
  const graph = speeds.map((v) => '▁▂▃▄▅▆▇█'[Math.min(7, Math.floor((v / top) * 8))]).join('');
  const profile = /profile-level-id=(\w+)/.exec(codec?.sdpFmtpLine || '');
  const dropped = inb.framesDropped ?? video.getVideoPlaybackQuality?.().droppedVideoFrames;
  return [
    ['Resolution', `${inb.frameWidth}x${inb.frameHeight} → ${Math.round(view.cw * view.z * devicePixelRatio)}x${Math.round(view.ch * view.z * devicePixelRatio)} on screen`],
    ['Frames', decoded ? `${fps.toFixed(0)}${r ? ' of ' + r.fps : ''} fps` : 'screen still, nothing sent'],
    ['Decoded', list(inb.framesDecoded, dropped != null && dropped + ' dropped', has('freezeCount') && inb.freezeCount + ' gaps')],
    ['Codec', list(codec ? codec.mimeType.replace('video/', '') : 'H264', profile && profile[1], r && r.enc)],
    ['Speed', `${mbps.toFixed(1)} Mbit/s` + (r ? `, limit ${(r.kbps / 1000).toFixed(1)} of ${top.toFixed(0)}` : '')],
    ['Activity', graph],
    ['Delay', list(`network ${rtt.toFixed(0)}`, `buffer ${jb.toFixed(0)}`, has('totalDecodeTime') && `decode ${(each('totalDecodeTime') * 1000).toFixed(1)}`) + ' ms'],
    ['Packets', list(`${inb.packetsLost || 0} lost (${lossPct.toFixed(1)}% now)`, has('nackCount') && inb.nackCount + ' resent')],
    ['Picture', list(has('qpSum') && decoded && `QP ${each('qpSum').toFixed(0)}`, has('keyFramesDecoded') && 'keyframes ' + inb.keyFramesDecoded, inb.pliCount && 'repairs ' + inb.pliCount)],
    ['Session', list(`${Math.floor(secs / 60)}:${String(secs % 60).padStart(2, '0')}`, `${(inb.bytesReceived / 1e6).toFixed(1)} MB`, cfg.mode, `zoom ${view.z.toFixed(2)}×`)],
  ].filter(([, v]) => v).map(([k, v]) => k.padStart(10) + '  ' + v).join('\n');
}

// ---------- view: fit, zoom and pan ----------
// iPhone safe-area insets (notch, home bar). The picture is fitted inside them so
// the PC's edges (taskbar, close buttons) don't sit under iOS's edge-swipe zones.
const safeProbe = document.createElement('div');
safeProbe.style.cssText = 'position:fixed;visibility:hidden;pointer-events:none;padding:' +
  'env(safe-area-inset-top) env(safe-area-inset-right) env(safe-area-inset-bottom) env(safe-area-inset-left)';
document.body.appendChild(safeProbe);
function safeInsets() {
  const s = getComputedStyle(safeProbe), n = (v) => parseFloat(v) || 0;
  return { t: n(s.paddingTop), r: n(s.paddingRight), b: n(s.paddingBottom), l: n(s.paddingLeft) };
}
const btnFit = $('btnFit');
const EDGE_SNAP = 6; // points: a touch this close to (or past) the picture's edge hits the PC's edge pixel
const view = {
  z: 1, px: 0, py: 0, cw: 0, ch: 0,
  ax: 0, ay: 0, aw: 1, ah: 1, // the safe area the picture lives in
  shown: '',                  // the transform on screen now
  kb: 0,                      // height the phone's keyboard and the Keys bar cover
  layout() {
    const vw = video.videoWidth || 16, vh = video.videoHeight || 9;
    const W = innerWidth, H = innerHeight, ins = safeInsets();
    this.ax = ins.l; this.ay = ins.t; this.aw = Math.max(1, W - ins.l - ins.r); this.ah = Math.max(1, H - ins.t - ins.b);
    const s = Math.min(this.aw / vw, this.ah / vh);
    this.cw = vw * s; this.ch = vh * s;
    video.style.width = this.cw + 'px'; video.style.height = this.ch + 'px';
    this.clamp(); this.apply(); placeHandle();
  },
  // Centre the picture in the safe area; when zoomed, pan only as far as keeps
  // the PC's edges reachable inside it.
  clamp() {
    const w = this.cw * this.z, h = this.ch * this.z;
    const ah = this.kb ? Math.max(60, innerHeight - this.ay - this.kb) : this.ah; // what the keyboard leaves
    this.px = w <= this.aw ? this.ax + (this.aw - w) / 2 : Math.min(this.ax, Math.max(this.ax + this.aw - w, this.px));
    this.py = h <= ah ? this.ay + (ah - h) / 2 : Math.min(this.ay, Math.max(this.ay + ah - h, this.py));
  },
  apply() {
    const t = `translate(${this.px}px, ${this.py}px) scale(${this.z})`;
    if (t === this.shown) return; // e.g. the cursor moved but the view didn't have to
    video.style.transform = this.shown = t;
    const fit = this.z <= 1.01;
    if (btnFit.hidden !== fit) btnFit.hidden = fit;
    this.askCursor();
  },
  // screen point -> 0..1 on the PC screen. Touches on the black bars, or just
  // inside the picture's edge, land exactly on the edge (taskbar, close button,
  // scrollbars), since fingers can't hit a 1-pixel target.
  toPC(x, y) {
    const w = this.z * this.cw, h = this.z * this.ch;
    let nx = (x - this.px) / w, ny = (y - this.py) / h;
    if (x - this.px < EDGE_SNAP) nx = 0; else if (this.px + w - x < EDGE_SNAP) nx = 1;
    if (y - this.py < EDGE_SNAP) ny = 0; else if (this.py + h - y < EDGE_SNAP) ny = 1;
    return [Math.min(1, Math.max(0, nx)), Math.min(1, Math.max(0, ny))];
  },
  pinch(z0, px0, py0, m0x, m0y, mx, my, scale) {
    const z = Math.min(5, Math.max(1, z0 * scale));
    const nx = (m0x - px0) / z0, ny = (m0y - py0) / z0; // content point under the fingers
    this.z = z; this.px = mx - nx * z; this.py = my - ny * z;
    this.clamp(); this.apply();
  },
  // Keep the PC cursor in view while zoomed in, and above the phone's keyboard:
  // you usually type where you last clicked. Otherwise only in Trackpad mode: in
  // Touch mode and Zoom mode you point at the picture yourself, and moving it under
  // your finger sends taps and drags astray. The PC sends the position when asked.
  wants: false,
  askCursor() {
    const w = !zoomMode && (this.kb > 0 || (this.z > 1.01 && cfg.mode !== 'touch'));
    if (w !== this.wants && isOpen()) { this.wants = w; send({ t: 'follow', d: w }); }
  },
  follow(x, y) {
    if (!this.wants || gesture.pinching || (cfg.mode === 'touch' && gesture.kind)) return;
    const W = innerWidth, H = innerHeight - this.kb;
    const X = this.px + this.z * x * this.cw, Y = this.py + this.z * y * this.ch;
    const mx = W * 0.22, my = H * 0.22;
    if (X < mx) this.px += mx - X; else if (X > W - mx) this.px -= X - (W - mx);
    if (Y < my) this.py += my - Y; else if (Y > H - my) this.py -= Y - (H - my);
    this.clamp(); this.apply();
  },
  reset() { this.z = 1; this.clamp(); this.apply(); },
  setKeyboard(h) {
    if (h === this.kb) return;
    this.kb = h; this.clamp(); this.apply(); this.askCursor();
  },
};
// iOS in Low Power Mode refuses to start video without a tap, even muted. Show
// our own start button then: the touch surface covers the one iOS draws.
const tapStart = $('tapStart');
function startVideo() {
  if (!cfg.screen) return;
  video.play().then(() => { tapStart.hidden = true; }, (err) => {
    if (err.name === 'NotAllowedError') tapStart.hidden = false;
  });
}
tapStart.onclick = startVideo;
video.addEventListener('playing', () => { tapStart.hidden = true; });
video.addEventListener('loadedmetadata', () => view.layout());
video.addEventListener('resize', () => view.layout());
addEventListener('resize', () => view.layout());

// ---------- pointer output ----------
// The first move in a screen frame goes out at once. Any more in the same frame
// go together at its end. They go as totals since connecting, over a channel that
// doesn't resend: the next message makes up for a lost one, so a lost packet
// can't hold the pointer up. The last one is repeated in case it was the lost one.
const out = {
  mx: 0, my: 0, wx: 0, wy: 0, raf: 0,
  n: 0, acts: 0, tx: 0, ty: 0, tu: 0, tw: 0, again: 0, // messages, clicks and keys, totals, repeat timer
  at: null, // where a finger drags in Touch mode, 0..1
  move(dx, dy) { this.at = null; this.mx += dx; this.my += dy; this.kick(); },
  wheel(dx, dy) { this.wx += dx; this.wy += dy; this.kick(); },
  point(x, y) { this.at = view.toPC(x, y); this.fresh = true; this.kick(); },
  kick() {
    if (this.raf) return;
    this.flush();
    this.raf = requestAnimationFrame(() => { this.raf = 0; this.flush(); });
  },
  flush() {
    const ix = Math.trunc(this.mx), iy = Math.trunc(this.my);
    const wx = Math.trunc(this.wx), wy = Math.trunc(this.wy);
    if (!(ix || iy || wx || wy || this.fresh)) return;
    this.fresh = false;
    this.mx -= ix; this.my -= iy; this.wx -= wx; this.wy -= wy;
    if (!isOpen()) return;
    this.tx += ix; this.ty += iy; this.tu += wx; this.tw += wy;
    this.n++; this.post(); this.repeat(2);
  },
  totals() { return { t: 'p', n: this.n, c: this.acts, x: this.tx, y: this.ty, u: this.tu, w: this.tw, a: this.at || undefined }; },
  post() {
    if (!ptrDc || ptrDc.readyState !== 'open') return send(this.totals());
    if (ptrDc.bufferedAmount < 400) ptrDc.send(JSON.stringify(this.totals())); // a stalled link: skip, don't pile up
  },
  repeat(times) {
    clearTimeout(this.again);
    if (times) this.again = setTimeout(() => { this.post(); this.repeat(times - 1); }, 40);
  },
  // Surely there before what comes next, so there's nothing left to repeat.
  settle() { this.flush(); clearTimeout(this.again); if (this.n) send(this.totals()); this.at = null; },
  reset() { clearTimeout(this.again); this.at = null; this.fresh = false; this.n = this.acts = this.tx = this.ty = this.tu = this.tw = 0; },
};
// Ctrl, Alt, Shift or Win armed on the Keys bar are held during the click or drag.
let clickMods = [];
function button(b, d) {
  if (d && mods.size) { clickMods = modList(); clickMods.forEach((vk) => send({ t: 'key', vk, d: true })); }
  out.settle(); send({ t: 'btn', b, d }); // press and let go where the pointer ended up
  if (!d && clickMods.length) { clickMods.forEach((vk) => send({ t: 'key', vk, d: false })); clickMods = []; clearMods(); }
}
function click(b) { button(b, true); button(b, false); }
function absAt(x, y) { out.settle(); const [nx, ny] = view.toPC(x, y); send({ t: 'abs', x: nx, y: ny }); }

// ---------- gestures ----------
const TAP_MS = 250, TAP_SLOP = 8, HOLD_MS = 450;
const gesture = {
  kind: null,        // 'one' | 'two' | 'three' | 'done' (ignore until all fingers lift)
  pinching: false,
};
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
  zoomMode = on; view.askCursor();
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
  if (!$('keys').hidden && !kbdOpen) { // back on the screen: close the Keys bar
    showKeys(false);
    if (mods.size) flash([...mods].join(' + ') + ' + your next tap or key');
  }
  if (!$('volume').hidden) showVolume(false);
  if (zoomMode) return zoomTouch('start', e);
  const p = pts(e), t = performance.now();
  if (p.length === 1 && !gesture.kind) {
    gesture.kind = 'one';
    g = { t0: t, x0: p[0].x, y0: p[0].y, lx: p[0].x, ly: p[0].y, lt: t, moved: false, dragging: false };
    const mine = g;
    g.hold = setTimeout(() => {
      if (g !== mine || g.moved || gesture.kind !== 'one') return;
      if (cfg.mode === 'touch') { absAt(g.x0, g.y0); click('r'); gesture.kind = 'done'; } // hold = right-click
      else { g.dragging = true; button('l', true); flash('Dragging: lift to drop'); } // hold = grab
    }, HOLD_MS);
  } else if (p.length === 2 && (gesture.kind === 'one' || !gesture.kind)) {
    if (gesture.kind === 'one') { clearTimeout(g.hold); if (g.dragging) button('l', false); }
    gesture.kind = 'two';
    const m = mid(p[0], p[1]);
    g = { t0: t, d0: dist(p[0], p[1]), m0: m, lm: m, lt: t, moved: false, mode: null,
      z0: view.z, px0: view.px, py0: view.py, vx: 0, vy: 0 };
  } else if (p.length === 3) {
    clearTimeout(g.hold);
    if (gesture.kind === 'one' && g.dragging) button('l', false); // two fingers landed at once during a drag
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
      if (!g.dragging) { g.dragging = true; absAt(g.x0, g.y0); button('l', true); }
      out.point(p[0].x, p[0].y);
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
      if (!cfg.screen) return; // no picture to zoom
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
    if (g.dragging) { button('l', false); return; }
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
// iOS cancels a touch when one of its own edge swipes (home bar, Control Centre)
// takes over. That must never count as a tap: just let go of anything held.
function onCancel(e) {
  e.preventDefault();
  if (zoomMode) { zg = null; return; }
  if (e.touches.length > 0) return;
  const kind = gesture.kind;
  gesture.kind = null; gesture.pinching = false;
  if (kind === 'one') { clearTimeout(g.hold); if (g.dragging) button('l', false); }
}
surface.addEventListener('touchend', onEnd, { passive: false });
surface.addEventListener('touchcancel', onCancel, { passive: false });
document.addEventListener('gesturestart', (e) => e.preventDefault()); // block page zoom (WebKit)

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
  else { // in parts: one message can't be larger than 64 KB
    const chars = Array.from(s);
    for (let i = 0; i < chars.length; i += 4000) send({ t: 'txt', s: chars.slice(i, i + 4000).join('') });
  }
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
kbd.addEventListener('blur', () => { kbdOpen = false; $('btnKbd').classList.remove('on'); placeKeys(); bumpToolbar(); });

// Keep the extra-keys bar sitting just above the iOS keyboard.
function placeKeys() {
  const keys = $('keys'), vv = window.visualViewport;
  if (kbdOpen && vv) {
    const covered = innerHeight - vv.height - vv.offsetTop;
    keys.style.bottom = Math.max(6, covered + 6) + 'px';
    view.setKeyboard(covered > 80 ? Math.round(covered + keys.offsetHeight + 8) : 0); // no: a keyboard on a cable
  } else { keys.style.bottom = ''; view.setKeyboard(0); }
}
if (window.visualViewport) { visualViewport.addEventListener('resize', placeKeys); visualViewport.addEventListener('scroll', placeKeys); }

// Extra keys + common shortcuts.
const KEY_BAR = [
  ['Esc', () => pressKey(VK.Esc)], ['Tab', () => pressKey(VK.Tab)],
  ['Ctrl', 'mod'], ['Alt', 'mod'], ['Shift', 'mod'], ['Win', 'mod'],
  ['←', () => pressKey(VK.Left), 'hold'], ['↑', () => pressKey(VK.Up), 'hold'], ['↓', () => pressKey(VK.Down), 'hold'], ['→', () => pressKey(VK.Right), 'hold'],
  ['Copy', () => send({ t: 'combo', mods: [VK.Ctrl], s: 'c' }), true],
  ['Paste', () => send({ t: 'combo', mods: [VK.Ctrl], s: 'v' })],
  ['Paste from phone', () => openPaste()],
  ['Undo', () => send({ t: 'combo', mods: [VK.Ctrl], s: 'z' })],
  ['Start', () => send({ t: 'combo', mods: [], vk: VK.Win })],
  ['Switch app', () => send({ t: 'combo', mods: [VK.Alt], vk: VK.Tab })],
  ['Desktop', () => send({ t: 'combo', mods: [VK.Win], s: 'd' })],
  ['Close app', () => send({ t: 'combo', mods: [VK.Alt], vk: VK.F4 })],
];
for (const [label, act, sep] of KEY_BAR) {
  const b = document.createElement('button');
  b.textContent = label;
  if (sep === true) b.classList.add('sep');
  if (act === 'mod') {
    b.classList.add('mod');
    b.onclick = () => { if (mods.has(label)) mods.delete(label); else mods.add(label); b.classList.toggle('armed', mods.has(label)); };
  } else if (sep === 'hold') { // holding it down repeats, like a real key
    let timer = 0, held = false;
    const stop = () => { clearTimeout(timer); clearInterval(timer); };
    b.addEventListener('pointerdown', () => {
      stop(); held = false;
      timer = setTimeout(() => { held = true; act(); timer = setInterval(act, 50); }, 400);
    });
    for (const ev of ['pointerup', 'pointercancel', 'pointerleave']) b.addEventListener(ev, stop);
    b.onclick = () => { if (!held) act(); held = false; };
  } else b.onclick = act;
  // keep the iOS keyboard open while tapping the bar
  b.addEventListener('pointerdown', (e) => { if (kbdOpen) e.preventDefault(); });
  $('keys').appendChild(b);
}

// ---------- clipboard sync ----------
// PC -> iPhone: text copied on the PC arrives here. iPhone browsers only let a page
// write the clipboard during a touch (and, over plain http, only through the old
// execCommand('copy')), so it's put on the iPhone clipboard at your next touch.
const clipIn = { id: -1, parts: [] };
let clipPending = null;
function clipFromPC(m) {
  if (m.i === 0) { clipIn.id = m.id; clipIn.parts = []; }
  if (m.id !== clipIn.id || m.i !== clipIn.parts.length) return;
  clipIn.parts.push(m.s);
  if (clipIn.parts.length === m.n) { clipPending = clipIn.parts.join(''); clipIn.parts = []; }
}
const clipEl = document.createElement('div');
clipEl.id = 'clipbuf';
document.body.appendChild(clipEl);
function copyToPhone(text) {
  let ok = false;
  try {
    if (kbdOpen) { // copy through the focused keyboard box, so the keyboard stays up
      kbd.value = text; kbd.setSelectionRange(0, text.length);
      ok = document.execCommand('copy');
      kbd.value = SENTINEL; kbd.setSelectionRange(SENTINEL.length, SENTINEL.length);
    } else {
      clipEl.textContent = text;
      const sel = getSelection(), r = document.createRange();
      r.selectNodeContents(clipEl); sel.removeAllRanges(); sel.addRange(r);
      ok = document.execCommand('copy');
      sel.removeAllRanges(); clipEl.textContent = '';
    }
  } catch {}
  return ok;
}
document.addEventListener('touchend', () => {
  if (clipPending == null) return;
  const t = clipPending; clipPending = null;
  if (copyToPhone(t)) flash('Copied from PC');
}, true);

// iPhone -> PC: the browser asks with its own small "Paste" button, then the text
// goes to the PC clipboard (and is pasted there). If it won't, there's a box to
// paste into.
const pasteSheet = $('pasteSheet'), pasteBox = $('pasteBox');
const CLIP_MAX = 200000; // characters; the PC drops anything longer
let clipOutId = 0;
async function openPaste() {
  try {
    const t = await navigator.clipboard.readText();
    if (t) return sendClipToPC(t);
  } catch {}
  pasteBox.value = '';
  pasteSheet.hidden = false;
  pasteBox.focus();
}
function closePaste() { pasteSheet.hidden = true; pasteBox.blur(); bumpToolbar(); }
function sendClipToPC(text) {
  if (!text) return;
  if (!isOpen()) return flash('Not sent: not connected to your PC');
  const chars = Array.from(text); // whole characters, so a cut never lands inside an emoji
  if (chars.length > CLIP_MAX) return flash('Not sent: too long');
  const CH = 4000, n = Math.ceil(chars.length / CH), id = ++clipOutId, paste = $('pasteAuto').checked;
  for (let i = 0; i < n; i++) send({ t: 'clip', id, i, n, s: chars.slice(i * CH, (i + 1) * CH).join(''), paste });
  flash(paste ? 'Pasted on PC' : 'Copied to PC clipboard');
}
pasteBox.addEventListener('paste', (e) => {
  const t = e.clipboardData && e.clipboardData.getData('text/plain');
  if (!t) return; // let it land in the box; Send picks it up
  e.preventDefault(); sendClipToPC(t); closePaste();
});
$('pasteSend').onclick = () => { sendClipToPC(pasteBox.value); closePaste(); };
$('pasteCancel').onclick = closePaste;
pasteSheet.addEventListener('click', (e) => { if (e.target === pasteSheet) closePaste(); });

// ---------- toolbar + settings ----------
function showKeys(on) {
  if (on && !$('volume').hidden) showVolume(false); // they share a place
  $('keys').hidden = !on;
  $('btnKeys').classList.toggle('on', on);
  placeKeys();
  if (!on) bumpToolbar();
}
// The toolbar hides itself after a few idle seconds (••• brings it back).
// It stays up while the Keys bar, the keyboard or Settings is open.
const HIDE_MS = 4000;
let hideTimer = 0;
function bumpToolbar() {
  clearTimeout(hideTimer);
  hideTimer = setTimeout(() => {
    if ($('keys').hidden && $('volume').hidden && !kbdOpen && sheet.hidden && pasteSheet.hidden) $('toolbar').classList.add('hidden');
  }, HIDE_MS);
}
$('toolbar').addEventListener('pointerdown', bumpToolbar);
$('keys').addEventListener('pointerdown', bumpToolbar);

// ---------- PC volume ----------
// iPhone browsers keep the side buttons to themselves (no event, and a page's
// volume is read-only), so this is a slider of our own. The PC is asked where it
// stands only while the slider is open.
const vol = $('vol');
let volMuted = false, volTouched = -1e9, volRaf = 0, volPoll = 0;
function showVolume(on) {
  $('volume').hidden = !on;
  $('btnVol').classList.toggle('on', on);
  clearInterval(volPoll);
  if (!on) return bumpToolbar();
  if (kbdOpen) kbd.blur();
  if (!$('keys').hidden) showKeys(false);
  send({ t: 'vol' });
  volPoll = setInterval(() => send({ t: 'vol' }), 1000); // it may change on the PC too
}
function volFromPC(m) {
  if (performance.now() - volTouched < 400) return; // an older answer would pull the slider back
  vol.disabled = $('btnMute').disabled = !m.ok;
  if (!m.ok) { $('volText').textContent = 'No sound'; return; }
  vol.value = Math.round(m.x * 100); volMuted = m.d;
  drawVolume();
}
function drawVolume() {
  $('volText').textContent = volMuted ? 'Muted' : vol.value + '%';
  $('btnMute').classList.toggle('on', volMuted);
  $('btnMute').setAttribute('aria-pressed', volMuted);
}
vol.oninput = () => {
  volTouched = performance.now(); volMuted = false;
  drawVolume();
  volRaf = volRaf || requestAnimationFrame(() => { volRaf = 0; send({ t: 'volset', x: vol.value / 100 }); });
};
$('btnMute').onclick = () => {
  volTouched = performance.now(); volMuted = !volMuted;
  drawVolume(); send({ t: 'mute', d: volMuted });
};
$('btnVol').onclick = () => showVolume($('volume').hidden);

function setMode(m) {
  cfg.mode = m; store.set('mode', m); view.askCursor();
  document.querySelectorAll('[data-mode]').forEach((b) => b.classList.toggle('on', b.dataset.mode === m));
}
document.querySelectorAll('[data-mode]').forEach((b) => (b.onclick = () => setMode(b.dataset.mode)));
$('btnKbd').addEventListener('pointerdown', (e) => { if (kbdOpen) e.preventDefault(); });
$('btnKbd').onclick = toggleKeyboard;
$('btnKeys').onclick = () => { if (!$('keys').hidden) clearMods(); showKeys($('keys').hidden); };
btnFit.onclick = () => view.reset();
// Screen off: the PC stops capturing and sends no picture, so touches have the
// Wi-Fi and the PC to themselves. Remembered, like the touch mode.
function setScreen(on) {
  cfg.screen = on; store.set('screen', on);
  $('btnScreen').classList.toggle('on', on);
  $('btnScreen').setAttribute('aria-pressed', on);
  $('btnZoom').hidden = !on; $('screenOff').hidden = on;
  video.style.visibility = on ? '' : 'hidden';
  send({ t: 'screen', d: on });
  if (on) { if (video.srcObject) startVideo(); return; }
  if (zoomMode) setZoomMode(false);
  tapStart.hidden = true; warnText = ''; showStatsBox(false); renderStatus();
  view.reset();
}
$('btnScreen').onclick = () => setScreen(!cfg.screen);
$('btnZoom').onclick = () => setZoomMode(!zoomMode);
// Park the ••• handle in the black bar beside the picture (landscape) so it
// doesn't cover the PC's system tray and clock in the bottom-right corner.
function placeHandle() {
  const hd = $('handle'), W = innerWidth, H = innerHeight;
  const rightGap = W - (view.ax + (view.aw + view.cw) / 2); // black bar right of the fitted picture
  hd.style.right = hd.style.bottom = '';
  if (rightGap >= hd.offsetWidth + 8) {
    hd.style.right = Math.max(4, (rightGap - hd.offsetWidth) / 2) + 'px';
    hd.style.bottom = Math.round(H * 0.18) + 'px'; // below the notch, clear of the rounded corner
  }
}
$('handle').onclick = () => { if (!$('toolbar').classList.toggle('hidden')) bumpToolbar(); };

const sheet = $('sheet');
// How to add the page to the Home Screen in the browser it's open in. All iPhone
// browsers use Safari's engine, so the app itself works the same in each.
function homeScreenSteps() {
  const ua = navigator.userAgent;
  if (/Android/i.test(ua)) return 'open the browser menu <b>⋮</b> and tap <b>Add to Home screen</b>';
  if (/CriOS/.test(ua)) return 'tap <b>Share</b> in the address bar, then <b>Add to Home Screen</b>';
  if (/FxiOS|EdgiOS/.test(ua)) return 'open the menu, tap <b>Share</b>, then <b>Add to Home Screen</b>';
  return 'tap <b>Share</b>, then <b>Add to Home Screen</b>';
}
$('btnSettings').onclick = () => {
  $('sens').value = cfg.sens; $('scroll').value = cfg.scroll; $('showStats').checked = cfg.stats;
  const a2 = $('a2hs');
  a2.hidden = !!navigator.standalone || matchMedia('(display-mode: standalone)').matches;
  a2.innerHTML = 'Tip: ' + homeScreenSteps() + ' to open Fingertip full screen, like an app.';
  sheet.hidden = false;
};
$('sens').oninput = (e) => { cfg.sens = +e.target.value; store.set('sens', cfg.sens); };
$('scroll').oninput = (e) => { cfg.scroll = +e.target.value; store.set('scroll', cfg.scroll); };
$('showStats').onchange = (e) => { cfg.stats = e.target.checked; store.set('stats', cfg.stats); if (!cfg.stats) showStatsBox(false); }; // report() shows it
$('btnReconnect').onclick = () => { sheet.hidden = true; retry = 0; connect(); bumpToolbar(); };
$('btnClose').onclick = () => { sheet.hidden = true; bumpToolbar(); };
sheet.addEventListener('click', (e) => { if (e.target === sheet) { sheet.hidden = true; bumpToolbar(); } });

setMode(cfg.mode);
setScreen(cfg.screen);
view.layout();
comeBack(); // connects, unless the page was opened in the background
bumpToolbar();
