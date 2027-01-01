// Fingertip phone client: shows the PC screen and turns touches into mouse
// and keyboard input. Plain JS, no build step; served by the agent.
'use strict';

const $ = (id) => document.getElementById(id);
const video = $('video'), surface = $('surface'), statusEl = $('status'), statsEl = $('stats');

// mark shows a button as on or off, to screen readers too.
function mark(b, on, cls = 'on') { b.classList.toggle(cls, on); b.setAttribute('aria-pressed', on); }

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
  full: store.get('full', false), // Android only
  screen: store.get('screen', true), // false: input only, the PC sends no picture
};

// Android phones shake a little when a hold is taken; iPhones don't let web apps.
const buzz = () => { try { if (navigator.vibrate) navigator.vibrate(12); } catch {} };
const android = /Android/i.test(navigator.userAgent);

// ---------- pairing ----------
// This phone's own key. The PC hands it out once, after someone there said yes.
let pairKey = store.get('key', '');
if (location.search) history.replaceState(null, '', '/');
const pairSheet = $('pairSheet'), btnPair = $('btnPair');
let pairing = false;
// This page came through the user's own Tailscale network (see tailscale.go).
const viaTailscale = location.hostname.endsWith('.ts.net');
const NO_PC = "Can't reach your PC. Is Fingertip running, and " + (viaTailscale ? 'is Tailscale connected on this phone and the PC?' : 'are you on the same Wi-Fi?');
function needPairing(expired) {
  setStatus('');
  if (pairing || !pairSheet.hidden) return;
  // The Home Screen app doesn't share its key with the browser, so pairing
  // before adding the icon would mean doing it twice.
  const app = navigator.standalone || matchMedia('(display-mode: standalone)').matches;
  $('pairText').innerHTML = expired ? 'For safety, your PC asks again every 14 days. Tap the button, then click Yes on your PC if the codes match.'
    : app || android /* Chrome and its Home Screen apps share the key */ ? 'Your PC will ask if this phone may connect.'
    : 'First add Fingertip to your Home Screen: ' + homeScreenSteps() + '. Then open it from there and pair.<br><br>To use it in the browser instead, pair here.';
  btnPair.classList.toggle('primary', !!(app || android || expired));
  pairSheetFor(false);
}
// The same sheet pairs a new phone and renews one before its 14 days are over.
function pairSheetFor(renew) {
  $('pairTitle').textContent = renew ? 'Renew pairing' : 'Pair with your PC';
  btnPair.textContent = renew ? 'Renew' : 'Pair this phone';
  $('btnPairLater').hidden = !renew;
  pairSheet.hidden = false;
}
const RENEW_DAYS = 5;
let pairedUntil = 0; // 0: the PC hasn't said
// offerRenewal asks while someone is likely near the PC to click Yes, so that the
// time doesn't run out while the phone is away. Never away from home, and after a
// "Later" not for a day.
function offerRenewal(days, link) {
  if (!(days > 0)) return;
  pairedUntil = Date.now() + days * 864e5;
  if (days > RENEW_DAYS || link !== 'home' || Date.now() - store.get('renewAsked', 0) < 864e5 || pairing || !pairSheet.hidden) return;
  renewSheet();
}
const daysText = (ms) => { const d = Math.floor(ms / 864e5 + 0.05); return d < 1 ? 'less than a day' : d === 1 ? '1 day' : d + ' days'; };
function renewSheet() {
  resetTouch();
  btnPair.classList.add('primary');
  $('pairText').textContent = `Your PC lets this phone in for another ${daysText(pairedUntil - Date.now())}. Renew it now, while you're near the PC to click Yes, and it's good for 14 days again.`;
  pairSheetFor(true);
}
async function pairNow() {
  if (pairing) return;
  pairing = true; btnPair.disabled = true; $('pairCode').hidden = true;
  const say = (t) => { $('pairText').textContent = t; };
  say('Asking your PC…');
  try {
    const r = await fetch('/pair', { method: 'POST', headers: { 'X-Pair-Id': 'new', 'X-Pair-Key': pairKey } });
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
        pairSheet.hidden = true; retry = 0;
        connect(); // also when renewing: the PC drops the old key once the new one is used
        return;
      }
      break;
    }
    say("Your PC didn't allow it. Check that you clicked Yes, then try again.");
  } catch { say(NO_PC); }
  finally { pairing = false; btnPair.disabled = false; $('pairCode').hidden = true; }
}
btnPair.onclick = pairNow;
$('btnPairLater').onclick = () => { if (!pairing) { pairSheet.hidden = true; store.set('renewAsked', Date.now()); } };

// ---------- status chip ----------
let statusText = '', flashText = '', warnText = '', shownStatus = '', flashTimer = 0;
function setStatus(t) { statusText = t; renderStatus(); }
// flash shows a short note over the status, which is still there when it ends.
function flash(t, ms = 1200) {
  flashText = t; renderStatus();
  clearTimeout(flashTimer); flashTimer = setTimeout(() => { flashText = ''; renderStatus(); }, ms);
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
let pc = null, dc = null, ptrDc = null, retry = 0, retryTimer = 0, joinTimer = 0, pingTimer = 0, statsTimer = 0, wakeLock = null, sessionId = '', offerReq = null;
const S = { rtt: 0, rttMax: 0, pings: [], weak: 0, // pings: when the unanswered ones went out
  rate: null, stuck: 0, since: 0 };

const isOpen = () => !!dc && dc.readyState === 'open';
const ACTS = new Set(['btn', 'key', 'combo', 'txt']); // the PC makes later moves wait for these
// put sends on a channel. send() throws when the channel is closing or its buffer
// is full; that must not break the touch or key being handled.
function put(ch, o) { try { ch.send(JSON.stringify(o)); return true; } catch { return false; } }
function send(o) {
  if (!isOpen()) return false;
  // Without a connection a click would wait and land seconds later, on whatever
  // is there by then. Letting go of a button or key is always sent.
  if (ACTS.has(o.t) && o.d !== false && pc.connectionState !== 'connected') return false;
  if (!put(dc, o)) return false;
  if (ACTS.has(o.t)) out.acts++;
  return true;
}

const OFFER_MS = 8000;
async function connect() {
  stopRetry(); takenOver = false;
  teardown();
  if (!pairKey) return needPairing();
  if (!window.RTCPeerConnection) { setStatus("This browser can't connect: WebRTC is off or missing. Lockdown Mode on an iPhone turns it off; otherwise try Safari or Chrome."); return; }
  if (!retry && statusText !== 'Reconnecting…') setStatus('Connecting…'); // when trying again, the reason stays up
  fetch('/ready', { cache: 'no-store' }).catch(() => {}); // opens the secure connection now, so the offer needn't wait for it
  const myPc = pc = new RTCPeerConnection({ iceServers: [] });
  const tr = myPc.addTransceiver('video', { direction: 'recvonly' });
  let noH264 = false;
  try {
    const caps = RTCRtpReceiver.getCapabilities('video').codecs.filter((c) => /h264/i.test(c.mimeType));
    caps.sort((a, b) => (/42e01f/.test(b.sdpFmtpLine) - /42e01f/.test(a.sdpFmtpLine)) ||
      (/packetization-mode=1/.test(b.sdpFmtpLine) - /packetization-mode=1/.test(a.sdpFmtpLine)));
    noH264 = !caps.length;
    if (caps.length && tr.setCodecPreferences) tr.setCodecPreferences(caps);
  } catch {}
  dc = myPc.createDataChannel('ctl', { ordered: true });
  ptrDc = myPc.createDataChannel('ptr', { ordered: false, maxRetransmits: 0 }); // never waits for a lost packet
  // Sound on a channel of its own, so neither the picture nor the pointer waits for it.
  // The PC sends none until it's asked to.
  const snd = myPc.createDataChannel('snd', { ordered: false, maxRetransmits: 0 });
  snd.binaryType = 'arraybuffer';
  snd.onopen = () => { if (myPc === pc) sound.opened(); };
  snd.onmessage = (e) => { if (myPc === pc) sound.play(e.data); };
  dc.onopen = () => {
    view.wants = false; view.askCursor();
    endWord(); // what was typed before now didn't reach the PC
    send({ t: 'screen', d: cfg.screen }); // in case it was switched while connecting
    ping(); pingTimer = setInterval(ping, 500);
    clearInterval(statsTimer); statsTimer = setInterval(report, 1000);
  };
  dc.onclose = () => { if (myPc === pc) scheduleRetry(5000); }; // the PC ended it: don't wait for ICE to notice
  dc.onmessage = (e) => {
    if (myPc !== pc) return; // e.g. "taken" for a connection this phone replaced itself
    let m;
    try { m = JSON.parse(e.data); } catch { return; }
    if (!m) return;
    if (m.t === 'at') pointer.heard(m);
    else if (m.t === 'shape') pointer.shape(m);
    else if (m.t === 'nocur') pointer.reset(); // it's in the video after all
    else if (m.t === 'cur') view.follow(m.x, m.y);
    else if (m.t === 'clip') clipFromPC(m);
    else if (m.t === 'vol') volFromPC(m);
    else if (m.t === 'sound') sound.failed();
    else if (m.t === 'files') filesCopied();
    else if (m.t === 'taken') onTaken();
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
    if (st === 'connected') { stopRetry(); S.since = S.since || now(); setStatus(''); keepAwake(); }
    if (st === 'disconnected') rideOut(myPc);
    if (st === 'failed' || st === 'closed') scheduleRetry(5000);
  };
  let limit = 0;
  try {
    const offer = await myPc.createOffer();
    await myPc.setLocalDescription(offer);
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
    limit = setTimeout(() => req.abort(), OFFER_MS);
    const r = await fetch('/offer', {
      method: 'POST', signal: req.signal,
      headers: { 'Content-Type': 'application/json', 'X-Pair-Key': pairKey, 'X-Screen': cfg.screen ? 'on' : 'off', 'X-Cursor': 'on' /* this page draws the pointer */ },
      body: JSON.stringify(myPc.localDescription),
    });
    const problem = r.ok ? '' : (await r.text()).trim();
    if (myPc !== pc) return;
    if (r.status === 401) { pairKey = ''; store.set('key', ''); teardown(); return needPairing(problem === 'pairing expired'); } // the PC forgot this phone, or 14 days are over
    if (problem) { setStatus(noH264 ? "This browser can't play the PC's picture (H.264 video). Try another browser." : 'Your PC says: ' + problem); scheduleRetry(5000); return; }
    sessionId = r.headers.get('X-Session') || '';
    // The PC was restarted with a newer phone app: load it.
    const build = r.headers.get('X-Build'), days = Number(r.headers.get('X-Pair-Days'));
    S.link = r.headers.get('X-Link') || ''; // home, direct, relay or unknown
    if (build && appBuild && build !== appBuild) { teardown(true); location.reload(); return; }
    appBuild = appBuild || build;
    await myPc.setRemoteDescription(await r.json());
    if (myPc === pc) offerRenewal(days, S.link);
    // The PC answered, but nothing gets through. Normally this takes well under a
    // second, and the browser itself takes half a minute to say so.
    if (myPc === pc) joinTimer = setTimeout(() => {
      if (!['new', 'connecting'].includes(myPc.connectionState)) return;
      setStatus("Your PC answers, but the connection is blocked. Allow Fingertip in the PC's firewall."); scheduleRetry();
    }, viaTailscale ? 12000 : 6000); // relayed connections take longer to find a way
  } catch (err) {
    if (myPc === pc) { setStatus(NO_PC); scheduleRetry(); }
  } finally { clearTimeout(limit); }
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

function stopRetry() { clearTimeout(retryTimer); retryTimer = 0; }
function scheduleRetry(most = 2000) {
  if (retryTimer || document.hidden) return; // one lost connection is reported in several ways
  const wait = Math.min(most, 250 * 2 ** retry++);
  if (!statusText) setStatus('Reconnecting…');
  retryTimer = setTimeout(connect, wait);
}
// The Wi-Fi is back: don't sit out the wait, or a request sent into the old network.
addEventListener('online', () => {
  const st = pc && pc.connectionState;
  if (document.hidden || st === 'connected' || st === 'disconnected') return; // rideOut is on that one
  if (pc || retryTimer) { retry = 0; connect(); }
});

// Another device connected to the PC. Don't reconnect by itself: the two would
// take the PC from each other forever. A tap (see surface.onclick) takes it back.
let takenOver = false;
function onTaken() {
  stopRetry(); resetTouch(); teardown();
  takenOver = true; takeBack = false; warnText = ''; tapStart.hidden = true; showStatsBox(false);
  setStatus('Another device is using your PC. Tap to connect here.');
  if (wakeLock) wakeLock.release().catch(() => {});
}

// teardown closes the connection. leaving=true means the app is going to the
// background: tell the PC to stop capturing right away, by the data channel
// and, in case iOS freezes the page before that gets out, by a beacon.
function teardown(leaving = false) {
  clearInterval(pingTimer); clearInterval(statsTimer); clearTimeout(joinTimer);
  if (dc && dc.readyState === 'open') { try { dc.send('{"t":"release"}'); if (leaving) dc.send('{"t":"bye"}'); } catch {} }
  if (leaving && pc && sessionId && navigator.sendBeacon) {
    try { navigator.sendBeacon('/bye', JSON.stringify({ k: pairKey, s: sessionId })); } catch {}
  }
  sessionId = '';
  if (offerReq) offerReq.abort();
  if (pc) { const old = pc; pc = null; try { old.close(); } catch {} }
  dc = ptrDc = null; sound.gone(); out.reset(); pointer.reset();
  S.rtt = S.rttMax = S.weak = S.since = 0; S.pings = []; S.rate = null; S.stuck = 0; prevStats = null; speeds.length = 0;
}

const now = () => performance.timeOrigin + performance.now();
// Pings go over the channel that doesn't resend, so a lost packet isn't taken
// for a slow link.
function ping() {
  const t0 = now(), m = { t: 'ping', t0 };
  if (!isOpen()) return;
  S.pings.push(t0);
  if (ptrDc && ptrDc.readyState === 'open') put(ptrDc, m); else send(m);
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
function leave() { stopRetry(); resetTouch(); teardown(true); warnText = ''; statsEl.hidden = true; }
function comeBack() { if (!document.hidden && !pc) { retry = 0; connect(); } }
document.addEventListener('visibilitychange', () => (document.hidden ? leave() : comeBack()));
addEventListener('pagehide', leave);
addEventListener('pageshow', comeBack);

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
  sound.check();
  if (!isOpen() || pc.connectionState !== 'connected') { warnText = ''; renderStatus(); showStatsBox(false); return; }
  if (now() - S.since > 10000) retry = 0; // it lasts (no picture may come: screen off)
  if (!cfg.screen) { const rtt = worstRtt(); send({ t: 'net', x: rtt }); warnWeak(rtt > 80); prevStats = null; renderStatus(); showStatsBox(false); return; } // no picture to measure
  const myPc = pc, stats = await myPc.getStats().catch(() => null); // fails if it's just closing
  if (!stats || myPc !== pc || !isOpen() || !cfg.screen) return; // left, reconnected or screen off meanwhile
  let inb = null, pair = null;
  stats.forEach((s) => {
    if (s.type === 'inbound-rtp' && s.kind === 'video') inb = s;
    if (s.type === 'candidate-pair' && (s.nominated || s.selected) && s.state === 'succeeded') pair = s;
  });
  if (!inb) return;
  if (inb.framesDecoded) retry = 0; // it works. Just connecting isn't enough: a locked PC connects, then hangs up, again and again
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
    ['Delay', list(`network ${rtt.toFixed(0)}`, `buffer ${jb.toFixed(0)}`, sound.wait && `sound ${sound.wait.toFixed(0)}`, has('totalDecodeTime') && `decode ${(each('totalDecodeTime') * 1000).toFixed(1)}`) + ' ms'],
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
  W: 0, H: 0,                 // the page's size at the last layout
  ax: 0, ay: 0, aw: 1, ah: 1, // the safe area the picture lives in
  shown: '',                  // the transform on screen now
  kb: 0,                      // height the phone's keyboard and the Keys bar cover
  layout() {
    const vw = video.videoWidth || 16, vh = video.videoHeight || 9;
    const W = this.W = innerWidth, H = this.H = innerHeight, ins = safeInsets();
    this.ax = ins.l; this.ay = ins.t; this.aw = Math.max(1, W - ins.l - ins.r); this.ah = Math.max(1, H - ins.t - ins.b);
    const s = Math.min(this.aw / vw, this.ah / vh);
    this.cw = vw * s; this.ch = vh * s;
    video.style.width = this.cw + 'px'; video.style.height = this.ch + 'px';
    this.clamp(); this.apply(); pointer.draw(); placeHandle();
  },
  // Centre the picture in the safe area; when zoomed, pan only as far as keeps
  // the PC's edges reachable inside it.
  clamp() {
    const w = this.cw * this.z, h = this.ch * this.z;
    const ah = this.kb ? Math.max(60, this.H - this.ay - this.kb) : this.ah; // what the keyboard leaves
    this.px = w <= this.aw ? this.ax + (this.aw - w) / 2 : Math.min(this.ax, Math.max(this.ax + this.aw - w, this.px));
    this.py = h <= ah ? this.ay + (ah - h) / 2 : Math.min(this.ay, Math.max(this.ay + ah - h, this.py));
  },
  apply() {
    const t = `translate(${this.px}px, ${this.py}px) scale(${this.z})`;
    if (t === this.shown) return; // e.g. the cursor moved but the view didn't have to
    video.style.transform = this.shown = t;
    pointer.draw();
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
  // your finger sends taps and drags astray. A PC that shows the pointer in the video
  // sends the position when asked.
  wants: false,
  askCursor() {
    const w = !zoomMode && (this.kb > 0 || (this.z > 1.01 && cfg.mode !== 'touch'));
    if (w !== this.wants && isOpen()) { this.wants = w; send({ t: 'follow', d: w }); if (w) pointer.follow(); }
  },
  follow(x, y) {
    if (!this.wants || gesture.pinching || (cfg.mode === 'touch' && gesture.kind)) return;
    const W = this.W, H = this.H - this.kb; // asking the browser here would make it redo the layout
    const X = this.px + this.z * x * this.cw, Y = this.py + this.z * y * this.ch;
    const mx = W * 0.22, my = H * 0.22;
    if (X < mx) this.px += mx - X; else if (X > W - mx) this.px -= X - (W - mx);
    if (Y < my) this.py += my - Y; else if (Y > H - my) this.py -= Y - (H - my);
    this.clamp(); this.apply();
  },
  reset() { this.z = 1; this.clamp(); this.apply(); },
  setKeyboard(h) {
    if (h === this.kb) return;
    this.kb = h; this.clamp(); this.apply(); this.askCursor(); pointer.follow();
  },
};
// The PC's mouse pointer (cursor.js).
const pointer = new PointerView($('pointer'), () => ({ x: view.px, y: view.py, w: view.cw * view.z }), (x, y) => view.follow(x, y));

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
addEventListener('resize', () => {
  view.layout();
  for (const ms of [100, 500]) setTimeout(() => view.layout(), ms); // right after a rotation iOS may still give the old size
});

// ---------- pointer output ----------
// The first move in a screen frame goes out at once. Any more in the same frame
// go together at its end. They go as totals since connecting, over a channel that
// doesn't resend: the next message makes up for a lost one, so a lost packet
// can't hold the pointer up. The last one is repeated in case it was the lost one.
const out = {
  mx: 0, my: 0, wx: 0, wy: 0, raf: 0,
  n: 0, sure: 0, acts: 0, tx: 0, ty: 0, tu: 0, tw: 0, again: 0, // messages, last one sent surely, clicks and keys, totals, repeat timer
  at: null, puts: 0, fresh: false, // where Touch mode put the pointer: [x, y, count]
  move(dx, dy) { if (this.fresh) this.flush(); this.at = null; this.mx += dx; this.my += dy; this.kick(); },
  // put the pointer at a screen point (Touch mode). The count tells the PC a new one from a repeat.
  put(x, y) { const r = (v) => Math.round(v * 1e5) / 1e5, [nx, ny] = view.toPC(x, y); this.at = [r(nx), r(ny), ++this.puts]; this.fresh = true; this.kick(); },
  wheel(dx, dy) { this.wx += dx; this.wy += dy; this.kick(); },
  kick() {
    if (this.raf) return;
    this.flush();
    this.raf = requestAnimationFrame(() => { this.raf = 0; this.flush(); });
  },
  flush() {
    const ix = Math.trunc(this.mx), iy = Math.trunc(this.my);
    const wx = Math.trunc(this.wx), wy = Math.trunc(this.wy);
    if (!(ix || iy || wx || wy || this.fresh)) return;
    const at = this.fresh ? this.at : null;
    this.fresh = false;
    this.mx -= ix; this.my -= iy; this.wx -= wx; this.wy -= wy;
    if (!isOpen()) return;
    this.tx += ix; this.ty += iy; this.tu += wx; this.tw += wy;
    this.n++; this.post(); this.repeat(2); pointer.moved(this.n, ix, iy, at);
  },
  totals(ask) { return { t: 'p', ask, n: this.n, c: this.acts, x: this.tx, y: this.ty, u: this.tu, w: this.tw, a: this.at || undefined }; },
  post(ask) { // ask: the PC's answer is overdue
    if (!ptrDc || ptrDc.readyState !== 'open') return send(this.totals(ask));
    if (ptrDc.bufferedAmount < 400) put(ptrDc, this.totals(ask)); // a stalled link: skip, don't pile up
  },
  repeat(times) {
    clearTimeout(this.again);
    if (times) this.again = setTimeout(() => { this.post(); this.repeat(times - 1); }, 40);
    else if (pointer.waiting) this.again = setTimeout(() => { if (pointer.waiting) { this.post(true); this.repeat(0); } }, 250); // a gap in the Wi-Fi
  },
  // The pointer must be where the user sees it before a click. Normally it is. But
  // somebody may have moved the PC's mouse a moment ago, and the phone can't know yet.
  aim() {
    this.flush();
    const p = cfg.mode === 'touch' ? null : pointer.here(); // Touch mode has just put it there
    if (p) { this.at = [...p.map((v) => Math.round(v * 1e5) / 1e5), ++this.puts]; this.fresh = true; }
  },
  // Surely there before what comes next.
  settle() { this.flush(); if (this.n > this.sure && send(this.totals())) this.sure = this.n; },
  reset() { clearTimeout(this.again); this.at = null; this.fresh = false; this.n = this.puts = this.sure = this.acts = this.tx = this.ty = this.tu = this.tw = 0; },
};
// Ctrl, Alt, Shift or Win armed on the Keys bar are held during the click or drag.
let clickMods = [];
function button(b, d) {
  if (d) endWord();
  if (d && mods.size) { clickMods = modList(); clickMods.forEach((vk) => send({ t: 'key', vk, d: true })); }
  out.aim(); out.settle(); send({ t: 'btn', b, d }); // press and let go where the pointer ended up
  if (!d && clickMods.length) { clickMods.forEach((vk) => send({ t: 'key', vk, d: false })); clickMods = []; clearMods(); }
}
function click(b) { button(b, true); button(b, false); }

// ---------- gestures ----------
const TAP_MS = 350, TAP_SLOP = 8, HOLD_MS = 450;
const AGAIN_MS = 350, AGAIN_PT = 14; // Touch mode: a second tap this soon and close is a double-click
const gesture = {
  kind: null,        // 'one' | 'two' | 'three' | 'done' (ignore until all fingers lift)
  pinching: false,
};
let g = {};          // per-gesture scratch
let lastTap = { t: -1e9, x: 0, y: 0 }; // Touch mode
let momentum = 0;

// Only fingers on the picture count (targetTouches), not one resting on a button.
// when: the time the finger did it, which a busy phone may only tell us later.
function when(e) { const n = performance.now(); return Math.abs(n - e.timeStamp) < 2000 ? e.timeStamp : n; }
// Speed from several events: a single one is too jumpy (they come unevenly).
function smooth(old, now, dt, ms) { return old + (now - old) * (1 - Math.exp(-dt / ms)); }
// The travel it took to tell a move from a tap isn't lost: it's added over the next
// 12 points or so, so the pointer goes as far as the finger did, without a jump.
function giveBack(g, dx, dy) {
  const k = Math.min(1, Math.hypot(dx, dy) / 12), x = g.rx * k, y = g.ry * k;
  g.rx -= x; g.ry -= y;
  return [dx + x, dy + y];
}
// Slow is finer than the finger, fast goes further. v: points per ms.
function pointerGain(v) {
  const k = v < 0.15 ? 0.7 + 0.3 * Math.max(0, v - 0.03) / 0.12 : 1 + 1.6 * Math.min(2.5, v - 0.15);
  return (cfg.sens * k) / Math.sqrt(view.z);
}
function pts(e) { return Array.from(e.targetTouches).map((t) => ({ x: t.clientX, y: t.clientY })); }
const dist = (a, b) => Math.hypot(a.x - b.x, a.y - b.y);
const mid = (a, b) => ({ x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 });

function letGo() { clearTimeout(g.hold); if (g.dragging) { g.dragging = false; button('l', false); } }
// resetTouch forgets the touch in progress: its end may never arrive here.
function resetTouch() {
  letGo(); cancelAnimationFrame(momentum); momentum = 0;
  gesture.kind = null; gesture.pinching = false; zg = null;
}

// ---------- Zoom mode: magnify the picture on the phone only ----------
// Nothing is sent to the PC: one finger pans, two fingers pinch-zoom (and pan),
// double-tap toggles between fit and 2.5×.
let zoomMode = false, zg = null, lastViewTap = { t: 0, x: 0, y: 0 };
function setZoomMode(on) {
  resetTouch();
  zoomMode = on; view.askCursor();
  mark($('btnZoom'), on);
  flash(on ? 'Zoom mode: pinch, drag to look around. Your PC is not touched.' : 'Zoom mode off: touches control the PC again');
}
function zoomTouch(type, e) {
  const p = pts(e), t = when(e);
  if (type === 'start') {
    if (p.length >= 2) {
      const m = mid(p[0], p[1]);
      zg = { two: true, d0: dist(p[0], p[1]), m0: m, z0: view.z, px0: view.px, py0: view.py };
    } else zg = { two: false, lx: p[0].x, ly: p[0].y, x0: p[0].x, y0: p[0].y, t0: t, moved: false };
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
  } else if (type === 'end' && e.targetTouches.length === 0 && zg) {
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

let takeBack = false; // this touch began on "Tap to connect here"; one from before must not count
surface.onclick = () => { if (takenOver) { retry = 0; connect(); } }; // with a mouse
surface.addEventListener('touchstart', (e) => {
  e.preventDefault();
  if (takenOver) { takeBack = true; return; } // when it's lifted, so that the touch does nothing else
  if (retryTimer && retry > 1) connect(); // waiting between tries: a touch means now
  const gliding = momentum !== 0; // this touch stops the scrolling, so it's not a tap
  cancelAnimationFrame(momentum); momentum = 0;
  if (!$('keys').hidden && !kbdOpen) { // back on the screen: close the Keys bar
    showKeys(false);
    if (mods.size) flash([...mods].join(' + ') + ' + your next tap or key');
  }
  if (!$('volume').hidden) showVolume(false);
  if (zoomMode) return zoomTouch('start', e);
  const p = pts(e), t = when(e), was = gesture.kind;
  if (p.length === 1) {
    letGo();
    gesture.kind = 'one';
    g = { t0: t, x0: p[0].x, y0: p[0].y, lx: p[0].x, ly: p[0].y, lt: t, v: 0, rx: 0, ry: 0, moved: false, dragging: false, quiet: gliding };
    const mine = g;
    g.hold = setTimeout(() => {
      if (g !== mine || g.moved || gesture.kind !== 'one') return;
      if (cfg.mode === 'touch') { out.put(g.x0, g.y0); click('r'); buzz(); gesture.kind = 'done'; } // hold = right-click
      else if (Math.hypot(g.lx - g.x0, g.ly - g.y0) > 5) startMove(); // moving slowly, not holding
      else { g.dragging = true; button('l', true); buzz(); flash('Dragging: lift to drop'); } // hold = grab
    }, HOLD_MS);
  } else if (p.length === 2 && was !== 'three' && was !== 'done') {
    letGo();
    const again = was === 'two' ? g : {}; // one finger lifted and came back: go on from where it is now
    const m = mid(p[0], p[1]);
    g = { t0: t, d0: dist(p[0], p[1]), m0: m, lm: m, lt: t, mode: again.mode || null, axis: again.axis || '',
      quiet: gliding || (!!was && (g.moved || g.quiet)), // not a tap
      z0: view.z, px0: view.px, py0: view.py, vx: 0, vy: 0, rx: 0, ry: 0 };
    gesture.kind = 'two';
  } else if (p.length >= 3 && was !== 'three' && was !== 'done') { // fingers can land together
    letGo();
    gesture.kind = was && (g.moved || g.mode) ? 'done' : 'three'; // one more finger while scrolling isn't a tap
    g = { t0: t };
  }
}, { passive: false });

function startMove() { g.moved = true; clearTimeout(g.hold); g.rx = g.lx - g.x0; g.ry = g.ly - g.y0; }

surface.addEventListener('touchmove', (e) => {
  e.preventDefault();
  if (zoomMode) return zoomTouch('move', e);
  const p = pts(e), t = when(e);
  if (gesture.kind === 'one' && p.length === 1) {
    const dx = p[0].x - g.lx, dy = p[0].y - g.ly, dt = Math.max(1, t - g.lt);
    g.v = smooth(g.v, Math.hypot(dx, dy) / dt, dt, 25);
    // Once it's grabbed there's no tap to mistake it for: react sooner.
    if (!g.moved && Math.hypot(p[0].x - g.x0, p[0].y - g.y0) > (g.dragging ? 3 : TAP_SLOP)) startMove();
    g.lx = p[0].x; g.ly = p[0].y; g.lt = t;
    if (!g.moved) return;
    if (cfg.mode === 'trackpad') {
      const k = pointerGain(g.v), [x, y] = giveBack(g, dx, dy);
      out.move(x * k, y * k);
    } else {
      if (!g.dragging) { g.dragging = true; out.put(g.x0, g.y0); button('l', true); }
      out.put(p[0].x, p[0].y);
    }
  } else if (gesture.kind === 'two' && p.length === 2) {
    const m = mid(p[0], p[1]), d = dist(p[0], p[1]), dt = Math.max(1, t - g.lt);
    const dx = m.x - g.lm.x, dy = m.y - g.lm.y;
    if (!g.mode) { // fingers spreading/closing = zoom the phone view; moving together = scroll the PC
      const tx = m.x - g.m0.x, ty = m.y - g.m0.y, spread = Math.abs(d - g.d0), travel = Math.hypot(tx, ty);
      if (spread > 16 && spread > travel * 0.8) { // from here on, so the picture doesn't jump
        g.mode = 'pinch'; g.d0 = d; g.m0 = m; g.z0 = view.z; g.px0 = view.px; g.py0 = view.py;
      } else if (travel > 14 && spread <= travel * 0.8) {
        g.mode = 'scroll'; g.rx = g.lm.x - g.m0.x; g.ry = g.lm.y - g.m0.y;
        g.axis = Math.abs(ty) > 2 * Math.abs(tx) ? 'y' : Math.abs(tx) > 2 * Math.abs(ty) ? 'x' : '';
        if (cfg.mode === 'touch') out.put(g.m0.x, g.m0.y); // scroll what's under the fingers
      }
    }
    if (g.mode === 'pinch') {
      if (!cfg.screen) return; // no picture to zoom
      gesture.pinching = true;
      view.pinch(g.z0, g.px0, g.py0, g.m0.x, g.m0.y, m.x, m.y, d / g.d0);
    } else if (g.mode === 'scroll') {
      g.vx = smooth(g.vx, dx / dt, dt, 30); g.vy = smooth(g.vy, dy / dt, dt, 30);
      // Straight up and down stays straight, until the fingers clearly turn.
      const vx = Math.abs(g.vx), vy = Math.abs(g.vy);
      if ((g.axis === 'y' && vx > vy && vx > 0.1) || (g.axis === 'x' && vy > vx && vy > 0.1)) g.axis = '';
      scrollBy(...giveBack(g, dx, dy), g.axis);
    }
    g.lm = m; g.lt = t;
  }
}, { passive: false });

// Natural scrolling: the content follows the fingers.
function scrollBy(dx, dy, axis) {
  const k = (3 * cfg.scroll) / Math.sqrt(view.z);
  out.wheel(axis === 'y' ? 0 : -dx * k, axis === 'x' ? 0 : dy * k);
}

function onEnd(e) {
  e.preventDefault();
  if (takenOver) { if (takeBack && e.targetTouches.length === 0) surface.onclick(); return; }
  if (zoomMode) return zoomTouch('end', e);
  const t = when(e);
  if (e.targetTouches.length > 0) { if (gesture.kind === 'two') g.up = t; return; } // wait until every finger is up
  const kind = gesture.kind, touch = cfg.mode === 'touch';
  gesture.kind = null; gesture.pinching = false;
  if (kind === 'one') {
    if (g.dragging) return letGo();
    clearTimeout(g.hold);
    if (g.moved || g.quiet || t - g.t0 >= (touch ? HOLD_MS : TAP_MS)) return;
    if (touch) {
      // Fingers never hit the same spot twice, and Windows wants a double-click within
      // a few pixels: the second tap clicks where the first one did.
      if (t - lastTap.t < AGAIN_MS && dist(lastTap, { x: g.x0, y: g.y0 }) < AGAIN_PT) lastTap.t = t;
      else lastTap = { t, x: g.x0, y: g.y0 };
      out.put(lastTap.x, lastTap.y);
    }
    click('l');
  } else if (kind === 'two') {
    if (g.mode === 'scroll') { if ((g.up || t) - g.lt < 60) glide(g.vx, g.vy, g.axis); } // stopped first, then lifted: stay there
    else if (!g.mode && !g.quiet && t - g.t0 < 350) {
      if (touch) out.put(g.m0.x, g.m0.y);
      click('r');
    }
  } else if (kind === 'three') {
    if (t - g.t0 < 400) toggleKeyboard();
  }
}
// iOS cancels a touch when one of its own edge swipes (home bar, Control Centre)
// takes over. That must never count as a tap: just let go of anything held, and
// ignore the fingers that are still down.
function onCancel(e) {
  e.preventDefault(); takeBack = false;
  resetTouch();
  if (e.targetTouches.length > 0) gesture.kind = 'done';
}
surface.addEventListener('touchend', onEnd, { passive: false });
surface.addEventListener('touchcancel', onCancel, { passive: false });
document.addEventListener('gesturestart', (e) => e.preventDefault()); // block page zoom (WebKit)

// Momentum after a two-finger flick, like a real trackpad.
function glide(vx, vy, axis) {
  if (axis === 'y') vx = 0; else if (axis === 'x') vy = 0;
  if (Math.hypot(vx, vy) < 0.25) return;
  let last = performance.now();
  const step = (t) => {
    const dt = Math.min(32, t - last); last = t;
    vx *= Math.pow(0.95, dt / 16); vy *= Math.pow(0.95, dt / 16);
    scrollBy(vx * dt, vy * dt, axis);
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
function clearMods() { if (mods.size) { mods.clear(); document.querySelectorAll('#keys .mod').forEach((b) => mark(b, false, 'armed')); } }
function pressKey(vk) { send({ t: 'combo', mods: modList(), vk }); clearMods(); }
function typeChars(s) {
  if (!s) return;
  const chars = Array.from(s);
  if (mods.size) { for (const ch of chars) send({ t: 'combo', mods: modList(), s: ch }); clearMods(); }
  else for (let i = 0; i < chars.length; i += CHUNK) send({ t: 'txt', s: chars.slice(i, i + CHUNK).join('') });
}

// Android keyboards, and Japanese or Chinese ones, build a word up in the box
// (composition) and may still change it. The box is left alone until the word is
// done, and the PC gets only the difference each time.
let composing = false, typed = SENTINEL; // typed: the box as the PC has it
function resetBox() {
  composing = false; typed = SENTINEL; kbd.value = SENTINEL;
  if (kbdOpen) caretToEnd();
}
function caretToEnd() { kbd.setSelectionRange(kbd.value.length, kbd.value.length); }
// endWord: something else happens on the PC (a click, a key), so later changes to
// this word must not send Backspaces there.
function endWord() { if (typed !== SENTINEL) resetBox(); }
function syncBox() {
  const had = Array.from(typed), has = Array.from(kbd.value); // whole characters: an emoji is one Backspace
  let same = 0;
  while (same < had.length && had[same] === has[same]) same++;
  const add = has.slice(same).join(''), shortcut = mods.size > 0;
  typed = kbd.value;
  for (let i = same; i < had.length; i++) { // armed Ctrl/Alt... are for the new text, if there is any
    if (add) send({ t: 'combo', mods: [], vk: VK.Backspace }); else pressKey(VK.Backspace);
  }
  typeChars(add);
  if (shortcut && (add || same < had.length)) resetBox(); // the PC didn't type it, so it's no part of a word
}

kbd.addEventListener('beforeinput', (e) => {
  if (!e.cancelable) return; // it will be in the box: 'input' below sends it
  if (composing && e.inputType !== 'insertLineBreak' && e.inputType !== 'insertParagraph') return;
  switch (e.inputType) {
    case 'insertText': e.preventDefault(); typeChars(e.data); break;
    case 'insertLineBreak': case 'insertParagraph': e.preventDefault(); endWord(); pressKey(VK.Enter); break;
    case 'deleteContentBackward': e.preventDefault(); pressKey(VK.Backspace); break;
    case 'deleteWordBackward': e.preventDefault(); send({ t: 'combo', mods: [VK.Ctrl], vk: VK.Backspace }); break;
    case 'insertFromPaste': e.preventDefault(); typeChars(e.dataTransfer ? e.dataTransfer.getData('text/plain') : e.data); break;
    // anything else (e.g. composition keyboards) is handled by the 'input' fallback below
  }
});
kbd.addEventListener('compositionstart', () => { composing = true; });
kbd.addEventListener('compositionupdate', () => { composing = true; });
kbd.addEventListener('compositionend', () => { if (composing) { syncBox(); resetBox(); } });
kbd.addEventListener('input', (e) => { // whatever 'beforeinput' didn't take
  if (e.inputType === 'deleteCompositionText') return; // Safari empties the box just before putting in the final word
  syncBox();
  if (!composing) resetBox();
});
// Holding the space bar moves the caret. At the start, Backspace would do nothing.
document.addEventListener('selectionchange', () => {
  if (kbdOpen && !composing && kbd.selectionStart !== kbd.value.length) caretToEnd();
});
kbd.addEventListener('keydown', (e) => { // hardware keyboards: keys that don't produce text
  if (e.keyCode === 229) return; // the phone's keyboard is using it, e.g. to pick a word
  const map = { ArrowLeft: VK.Left, ArrowRight: VK.Right, ArrowUp: VK.Up, ArrowDown: VK.Down, Escape: VK.Esc,
    Tab: VK.Tab, Delete: VK.Del, Home: VK.Home, End: VK.End, PageUp: VK.PgUp, PageDown: VK.PgDn };
  const vk = map[e.key];
  const hwMods = [e.ctrlKey && VK.Ctrl, e.altKey && VK.Alt, e.metaKey && VK.Ctrl, e.shiftKey && VK.Shift].filter(Boolean);
  if (vk) { e.preventDefault(); endWord(); send({ t: 'combo', mods: [...hwMods, ...modList()], vk }); clearMods(); }
  else if ((e.ctrlKey || e.metaKey || e.altKey) && e.key.length === 1) { // Cmd+C on an iPad keyboard = Ctrl+C
    e.preventDefault(); send({ t: 'combo', mods: hwMods, s: e.key.toLowerCase() });
  }
});

let kbdOpen = false;
function toggleKeyboard() {
  if (kbdOpen) { kbd.blur(); return; }
  kbd.focus({ preventScroll: true });
}
kbd.addEventListener('focus', () => { kbdOpen = true; resetBox(); mark($('btnKbd'), true); showKeys(true); });
kbd.addEventListener('blur', () => { kbdOpen = false; resetBox(); mark($('btnKbd'), false); placeKeys(); bumpToolbar(); });

// Keep the extra-keys bar, and an open sheet, clear of the iOS keyboard.
function placeKeys() {
  const vv = window.visualViewport, covered = vv ? innerHeight - vv.height - vv.offsetTop : 0, keys = $('keys');
  keys.style.bottom = kbdOpen && vv ? Math.max(6, covered + 6) + 'px' : '';
  for (const el of [sheet, pasteSheet]) { el.style.top = vv ? vv.offsetTop + 'px' : ''; el.style.bottom = Math.max(0, covered) + 'px'; }
  view.setKeyboard(kbdOpen && covered > 80 ? Math.round(covered + keys.offsetHeight + 8) : 0); // less: a keyboard on a cable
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
  ['Files', () => openFiles()],
  ['Undo', () => send({ t: 'combo', mods: [VK.Ctrl], s: 'z' })],
  ['Start', () => send({ t: 'combo', mods: [], vk: VK.Win })],
  ['Switch app', () => send({ t: 'combo', mods: [VK.Alt], vk: VK.Tab })],
  ['Desktop', () => send({ t: 'combo', mods: [VK.Win], s: 'd' })],
  ['Close app', () => send({ t: 'combo', mods: [VK.Alt], vk: VK.F4 })],
];
const ARROWS = { '←': 'Left', '↑': 'Up', '↓': 'Down', '→': 'Right' };
for (const [label, act, sep] of KEY_BAR) {
  const b = document.createElement('button');
  if (ARROWS[label]) b.innerHTML = `<svg class="i ${ARROWS[label].toLowerCase()}" aria-hidden="true"><use href="#i-arrow"/></svg>`; // one arrow, turned
  else b.textContent = label;
  if (sep === true) b.classList.add('sep');
  if (ARROWS[label]) b.setAttribute('aria-label', ARROWS[label]);
  if (act === 'mod') {
    b.classList.add('mod'); mark(b, false, 'armed');
    b.onclick = () => { if (mods.has(label)) mods.delete(label); else mods.add(label); mark(b, mods.has(label), 'armed'); };
  } else if (sep === 'hold') { // holding it down repeats, like a real key
    let timer = 0, held = false;
    const stop = () => { clearTimeout(timer); clearInterval(timer); };
    b.addEventListener('pointerdown', () => {
      stop(); held = false;
      timer = setTimeout(() => { held = true; endWord(); act(); timer = setInterval(act, 50); }, 400);
    });
    for (const ev of ['pointerup', 'pointercancel', 'pointerleave']) b.addEventListener(ev, stop);
    b.onclick = () => { if (!held) { endWord(); act(); } held = false; };
  } else b.onclick = () => { endWord(); act(); };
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
      resetBox(); kbd.value = text; kbd.setSelectionRange(0, text.length);
      ok = document.execCommand('copy');
      resetBox();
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
const CHUNK = 4000; // characters in one message, well under the channel's limit
let clipOutId = 0;
async function openPaste() {
  try {
    const t = await navigator.clipboard.readText();
    if (t) return sendClipToPC(t);
  } catch {}
  pasteBox.value = '';
  openSheet(pasteSheet, pasteBox);
}
function closePaste() { pasteBox.blur(); closeSheet(pasteSheet); }
// sendClipToPC: false means the text didn't go, so the sheet keeps it.
function sendClipToPC(text) {
  if (!text) return true;
  if (!isOpen()) { flash('Not sent: not connected to your PC'); return false; }
  const chars = Array.from(text); // whole characters, so a cut never lands inside an emoji
  if (chars.length > CLIP_MAX) { flash('Not sent: too long'); return false; }
  const n = Math.ceil(chars.length / CHUNK), id = ++clipOutId, paste = $('pasteAuto').checked;
  for (let i = 0; i < n; i++) {
    if (!send({ t: 'clip', id, i, n, s: chars.slice(i * CHUNK, (i + 1) * CHUNK).join(''), paste })) { flash('Not sent: try again'); return false; }
  }
  flash(paste ? 'Pasted on PC' : 'Copied to PC clipboard');
  return true;
}
pasteBox.addEventListener('paste', (e) => {
  const t = e.clipboardData && e.clipboardData.getData('text/plain');
  if (!t || !sendClipToPC(t)) return; // let it land in the box; Send picks it up
  e.preventDefault(); closePaste();
});
$('pasteSend').onclick = () => { if (sendClipToPC(pasteBox.value)) closePaste(); };
$('pasteCancel').onclick = closePaste;
pasteSheet.addEventListener('click', (e) => { if (e.target === pasteSheet) closePaste(); });

// ---------- toolbar + settings ----------
// A sheet takes the focus and gives it back to the button that opened it.
let opener = null;
function openSheet(el, first) {
  opener = document.activeElement === kbd ? null : document.activeElement;
  el.hidden = false;
  if (first) first.focus({ preventScroll: true });
}
function closeSheet(el) { el.hidden = true; if (opener) opener.focus({ preventScroll: true }); opener = null; bumpToolbar(); }
document.addEventListener('keydown', (e) => {
  if (e.key !== 'Escape' || !closeOpenSheet()) return;
  e.preventDefault(); e.stopPropagation(); // not for the PC
}, true);
function closeOpenSheet() {
  if (!pairSheet.hidden && !$('btnPairLater').hidden) { $('btnPairLater').click(); return true; }
  const open = [sheet, pasteSheet, $('fileSheet')].find((el) => !el.hidden);
  if (open === pasteSheet) closePaste(); else if (open) closeSheet(open);
  return !!open;
}
function showKeys(on) {
  if (on && !$('volume').hidden) showVolume(false); // they share a place
  $('keys').hidden = !on;
  mark($('btnKeys'), on);
  placeKeys();
  if (!on) bumpToolbar();
}
// The toolbar hides itself after a few idle seconds (••• brings it back).
// It stays up while the Keys bar, the keyboard or Settings is open.
function showToolbar(on) { $('toolbar').classList.toggle('hidden', !on); $('handle').setAttribute('aria-expanded', on); }
const HIDE_MS = 4000;
let hideTimer = 0;
function bumpToolbar() {
  clearTimeout(hideTimer);
  hideTimer = setTimeout(() => {
    if ($('keys').hidden && $('volume').hidden && !kbdOpen && sheet.hidden && pasteSheet.hidden && $('fileSheet').hidden && !$('toolbar').querySelector(':focus-visible')) showToolbar(false);
  }, HIDE_MS);
}
$('toolbar').addEventListener('pointerdown', bumpToolbar);
$('keys').addEventListener('pointerdown', bumpToolbar);

// ---------- sound ----------
// Where the PC's sound plays: on the PC, on this phone (the PC is muted then) or on
// both. Off, nothing of it runs on either side. player.js plays it, not the browser's
// own WebRTC player: that one may fall behind by a second, and nothing can stop it.
const sound = {
  where: store.get('sound', 'pc'), open: false, asked: 'pc', told: false,
  ctx: null, node: null, taps: 0,
  wait: 0, sum: null, // how it does here, for the stats and the PC's log

  // sync brings the player and the PC in line with the choice. The PC sends, and
  // goes silent, only while this phone really plays.
  sync() {
    const on = this.where !== 'pc';
    try { navigator.audioSession.type = on ? 'playback' : 'auto'; } catch {} // or the iPhone's silent switch would mute it
    if (on && !this.ctx) this.start();
    if (!on && this.ctx) this.stop();
    const plays = on && this.open && !!this.node && this.ctx.state === 'running';
    const want = plays ? this.where : 'pc';
    if (this.open && want !== this.asked && send({ t: 'sound', s: want })) this.asked = want;
    if (plays) this.taps = 0;
  },
  start() {
    const Ctx = window.AudioContext || window.webkitAudioContext;
    if (!Ctx || !window.AudioWorkletNode) { this.where = 'pc'; this.draw(); flash("This browser can't play your PC's sound", 3000); return; }
    let ctx;
    try { ctx = new Ctx({ sampleRate: 48000, latencyHint: 'interactive' }); } catch { ctx = new Ctx(); }
    this.ctx = ctx;
    ctx.onstatechange = () => { if (ctx === this.ctx) this.sync(); }; // a phone call stops it, for example
    ctx.resume().catch(() => {});
    ctx.audioWorklet.addModule('/player.js').then(() => {
      if (ctx !== this.ctx) return;
      const node = this.node = new AudioWorkletNode(ctx, 'player', { numberOfInputs: 0, outputChannelCount: [2] });
      node.port.onmessage = (e) => this.heard(e.data);
      node.connect(ctx.destination);
      this.sync();
    }).catch(() => { if (ctx === this.ctx) this.failed(); });
    setTimeout(() => { // browsers want a touch first
      if (ctx === this.ctx && ctx.state !== 'running' && !this.told) { this.told = true; flash('Touch the screen to hear your PC', 3000); }
    }, 800);
  },
  stop() {
    const ctx = this.ctx;
    this.ctx = this.node = null; this.wait = 0; this.sum = null;
    ctx.close().catch(() => {});
  },
  // tap: browsers start sound only in a touch. iPhones sometimes never wake a player
  // again after a call, so after a few touches there is a new one.
  tap() {
    if (this.where === 'pc' || (this.ctx && this.ctx.state === 'running')) return;
    if (this.ctx && ++this.taps > 2) { this.taps = 0; this.stop(); }
    if (this.ctx) this.ctx.resume().catch(() => {}); else this.sync();
  },
  opened() { this.open = true; this.asked = 'pc'; if (this.node) this.node.port.postMessage('new'); if (this.ctx) this.ctx.resume().catch(() => {}); this.sync(); },
  gone() { this.open = false; this.asked = 'pc'; this.wait = 0; this.sum = null; },
  play(b) { if (this.node) this.node.port.postMessage(b, [b]); },

  check() { if (this.node && this.asked !== 'pc') this.node.port.postMessage('how'); },
  heard(m) {
    this.wait = m.n ? m.wait : 0;
    if (!m.n || !this.ctx) return;
    const s = this.sum = this.sum || { secs: 0, wait: 0, gaps: 0, skips: 0, lost: 0 };
    s.secs++; s.wait += m.wait; s.gaps += m.gaps; s.skips += m.skips; s.lost += m.lost;
    if (s.secs < 15) return;
    send({ t: 'heard', x: s.wait / s.secs, y: 1000 * (this.ctx.outputLatency || this.ctx.baseLatency || 0), n: s.gaps, i: s.skips, c: s.lost });
    this.sum = null;
  },

  set(where) { this.where = where; store.set('sound', where); this.draw(); this.sync(); },
  failed() { this.where = 'pc'; this.draw(); this.sync(); flash("Your PC can't send its sound right now", 3000); },
  draw() {
    document.querySelectorAll('[data-sound]').forEach((b) => mark(b, b.dataset.sound === this.where));
    $('volRow').hidden = this.where === 'phone'; $('volHint').hidden = this.where !== 'phone';
  },
};
document.querySelectorAll('[data-sound]').forEach((b) => (b.onclick = () => sound.set(b.dataset.sound)));
document.addEventListener('touchend', () => sound.tap(), true);
document.addEventListener('click', () => sound.tap(), true);

// ---------- PC volume ----------
// Phone browsers keep the side buttons to themselves (no event, and a page's
// volume is read-only), so this is a slider of our own. The PC is asked where it
// stands only while the slider is open.
const vol = $('vol');
let volMuted = false, volTouched = -1e9, volRaf = 0, volPoll = 0;
function showVolume(on) {
  $('volume').hidden = !on;
  mark($('btnVol'), on);
  clearInterval(volPoll);
  if (!on) return bumpToolbar();
  if (kbdOpen) kbd.blur();
  if (!$('keys').hidden) showKeys(false);
  send({ t: 'vol' });
  volPoll = setInterval(() => send({ t: 'vol' }), 1000); // it may change on the PC too
}
function volFromPC(m) {
  if (performance.now() - volTouched < 400) return; // an older answer would pull the slider back
  vol.disabled = $('btnMute').disabled = $('volDown').disabled = $('volUp').disabled = !m.ok;
  if (!m.ok) { $('volText').textContent = 'No sound'; return; }
  vol.value = Math.round(m.x * 100); volMuted = m.d;
  drawVolume();
}
function drawVolume() {
  $('volText').textContent = volMuted ? 'Muted' : vol.value + '%';
  mark($('btnMute'), volMuted);
}
vol.oninput = () => {
  volTouched = performance.now(); volMuted = false;
  drawVolume();
  volRaf = volRaf || requestAnimationFrame(() => { volRaf = 0; send({ t: 'volset', x: vol.value / 100 }); });
};
for (const [id, by] of [['volDown', -5], ['volUp', 5]]) $(id).onclick = () => { vol.value = +vol.value + by; vol.oninput(); };
$('btnMute').onclick = () => {
  volTouched = performance.now(); volMuted = !volMuted;
  drawVolume(); send({ t: 'mute', d: volMuted });
};
$('btnVol').onclick = () => showVolume($('volume').hidden);

function setMode(m) {
  cfg.mode = m; store.set('mode', m); view.askCursor();
  document.querySelectorAll('[data-mode]').forEach((b) => mark(b, b.dataset.mode === m));
}
document.querySelectorAll('[data-mode]').forEach((b) => (b.onclick = () => { setMode(b.dataset.mode); flash(b.getAttribute('aria-label')); }));
$('btnKbd').addEventListener('pointerdown', (e) => { if (kbdOpen) e.preventDefault(); });
$('btnKbd').onclick = toggleKeyboard;
$('btnKeys').onclick = () => { if (!$('keys').hidden) clearMods(); showKeys($('keys').hidden); };
btnFit.onclick = () => view.reset();
// Screen off: the PC stops capturing and sends no picture, so touches have the
// Wi-Fi and the PC to themselves. Remembered, like the touch mode.
function setScreen(on) {
  cfg.screen = on; store.set('screen', on);
  mark($('btnScreen'), on);
  $('btnZoom').hidden = !on; $('screenOff').hidden = on;
  video.style.visibility = on ? '' : 'hidden'; pointer.hide(!on);
  send({ t: 'screen', d: on });
  if (on) { if (video.srcObject) startVideo(); return; }
  if (zoomMode) setZoomMode(false);
  tapStart.hidden = true; warnText = ''; showStatsBox(false); renderStatus();
  view.reset();
}
$('btnScreen').onclick = () => { setScreen(!cfg.screen); if (cfg.screen) flash('Screen on'); };
$('btnZoom').onclick = () => setZoomMode(!zoomMode);
// Park the ••• handle in the black bar beside the picture (landscape) so it
// doesn't cover the PC's system tray and clock in the bottom-right corner.
function placeHandle() {
  const hd = $('handle'), W = innerWidth, H = innerHeight;
  const rightGap = W - (view.ax + (view.aw + view.cw) / 2); // black bar right of the fitted picture
  const w = hd.offsetWidth, beside = rightGap >= w + 8;
  hd.style.right = beside ? Math.max(4, (rightGap - w) / 2) + 'px' : '';
  hd.style.bottom = beside ? Math.round(H * 0.18) + 'px' : ''; // below the notch, clear of the rounded corner
}
$('handle').onclick = () => { const on = $('toolbar').classList.contains('hidden'); showToolbar(on); if (on) bumpToolbar(); };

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
  $('fullRow').hidden = !android || !document.fullscreenEnabled; $('full').checked = cfg.full;
  a2.innerHTML = 'Tip: ' + homeScreenSteps() + ' to open Fingertip full screen, like an app.';
  $('renewRow').hidden = !pairedUntil;
  $('renewText').textContent = 'Paired for another ' + daysText(pairedUntil - Date.now());
  openSheet(sheet, kbdOpen ? null : sheet.firstElementChild); // an open keyboard stays open
};
$('sens').oninput = (e) => { cfg.sens = +e.target.value; store.set('sens', cfg.sens); };
$('scroll').oninput = (e) => { cfg.scroll = +e.target.value; store.set('scroll', cfg.scroll); };
$('showStats').onchange = (e) => { cfg.stats = e.target.checked; store.set('stats', cfg.stats); if (!cfg.stats) showStatsBox(false); }; // report() shows it
$('btnReconnect').onclick = () => { closeSheet(sheet); retry = 0; connect(); };
$('btnClose').onclick = () => closeSheet(sheet);
$('btnRenew').onclick = () => { closeSheet(sheet); renewSheet(); };
sheet.addEventListener('click', (e) => { if (e.target === sheet) closeSheet(sheet); });

sound.draw();
setMode(cfg.mode);
setScreen(cfg.screen);
view.layout();
comeBack(); // connects, unless the page was opened in the background
bumpToolbar();
