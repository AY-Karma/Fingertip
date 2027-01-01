// Run by TestSoundPlayer with a file of packets: 20 s of a 440 Hz note. It plays them
// through web/player.js over a made-up Wi-Fi, one audio block at a time.
const fs = require('fs'), path = require('path');
let Player;
globalThis.sampleRate = 48000;
globalThis.AudioWorkletProcessor = class { constructor() { this.port = { postMessage: (m) => (this.said = m) }; } };
globalThis.registerProcessor = (_, c) => (Player = c);
new Function(fs.readFileSync(path.join(__dirname, 'web/player.js'), 'utf8'))();

const file = fs.readFileSync(process.argv[2]), SIZE = 424, packets = [];
for (let i = 0; i < file.length; i += SIZE) packets.push(Uint8Array.from(file.subarray(i, i + SIZE)).buffer);
let bad = 0;
const check = (ok, what) => { if (!ok) { bad++; console.log('WRONG: ' + what); } };
let seed = 1;
const rnd = () => (seed = (seed * 16807) % 2147483647) / 2147483647;

// way(i) is when packet i arrives, in ms after it was sent, or null if it's lost.
function play(name, rate, way, drift = 1) {
  sampleRate = rate; seed = 1;
  const p = new Player(), ms = 128 / (rate / 1000), come = [];
  let after = 0; // Wi-Fi keeps the order
  packets.forEach((b, i) => { const w = way(i); if (w != null) come.push([(after = Math.max(after, i * 10 * drift + w)), b]); });
  const out = [], waits = [];
  let silent = 0, jump = 0, last = 0;
  for (let t = 0; t < packets.length * 10 * drift; t += ms) {
    while (come.length && come[0][0] <= t) p.port.onmessage({ data: come.shift()[1] });
    const o = [new Float32Array(128), new Float32Array(128)];
    p.process([], [o]);
    for (const v of o[0]) { jump = Math.max(jump, Math.abs(v - last)); last = v; }
    if (t > 1000 && p.playing) waits.push((p.w - p.r) / 48);
    if (t > 1000 && !p.playing) silent += ms;
    out.push(...o[0]);
  }
  p.port.onmessage({ data: 'how' });
  const mean = waits.reduce((a, b) => a + b, 0) / waits.length, most = Math.max(...waits), end = waits.slice(-300).reduce((a, b) => a + b, 0) / 300;
  const s = p.said;
  console.log(`${name}: waits ${mean.toFixed(0)} ms (at the end ${end.toFixed(0)}, most ${most.toFixed(0)}), ${s.gaps} gaps, ${s.skips} skips, ${s.lost} lost, silent ${silent.toFixed(0)} ms, biggest step ${jump.toFixed(3)}`);
  check(most <= 161, 'too far behind');
  return { out, mean, end, silent, jump, ...s };
}

let r = play('steady', 48000, () => 3);
check(!r.gaps && !r.skips && !r.silent && r.end < 35, 'steady Wi-Fi should be perfect');
check(r.jump < 0.035, 'clicks'); // the note's own steepest step is 0.029
{ // is it the same note, and clean? Compare a second of it with the best fitting sine.
  const y = r.out.slice(-48000), rmsOf = (a) => Math.sqrt(a.reduce((s, v) => s + v * v, 0) / a.length);
  let best = 0;
  for (let f = 438; f < 446; f += 0.02) {
    let a = 0, b = 0;
    y.forEach((v, i) => { a += v * Math.sin((2 * Math.PI * f * i) / 48000); b += v * Math.cos((2 * Math.PI * f * i) / 48000); });
    best = Math.max(best, (Math.hypot(a, b) * 2) / y.length);
  }
  console.log(`note: loudness ${rmsOf(y).toFixed(3)} (0.354 sent), ${((100 * best) / Math.SQRT2 / rmsOf(y)).toFixed(2)}% of it pure`);
  check(Math.abs(rmsOf(y) - 0.3536) < 0.01 && best / Math.SQRT2 / rmsOf(y) > 0.995, 'not the note that was sent');
}
r = play('44.1 kHz speaker', 44100, () => 3);
check(!r.gaps && !r.silent, 'another speaker rate');
r = play("a phone's clock 0.02% slower", 48000, () => 3, 0.9998); check(!r.gaps && !r.skips && r.end < 35, 'drift');
r = play("a phone's clock 0.02% faster", 48000, () => 3, 1.0002); check(!r.gaps && !r.skips, 'drift');
r = play('arrives unevenly, up to 40 ms', 48000, () => rnd() * 40); check(r.silent < 200, 'uneven');
// Wi-Fi that hands over everything at once, every 60 ms.
r = play('in bursts every 60 ms', 48000, (i) => 60 - ((i * 10) % 60)); check(r.gaps < 6 && r.mean < 100, 'bursts');
r = play('a hiccup of 150 ms every 3 s', 48000, (i) => { const t = (i * 10) % 3000; return t < 150 ? 150 - t : 3; });
check(r.mean < 90 && r.silent < 1000, 'hiccups');
r = play('one stall of 1.5 s', 48000, (i) => { const t = i * 10 - 5000; return t >= 0 && t < 1500 ? 1500 - t : 3; });
check(r.end < 40 && r.silent < 1700, 'stall');
r = play('2% lost', 48000, () => (rnd() < 0.02 ? null : 3)); check(!r.gaps && r.jump < 0.05, 'losses');
process.exit(bad ? 1 : 0);
