// Plays the PC's sound (see sound.go), on the browser's audio thread.
//
// What plays must be what the picture shows now, so the sound never piles up: after
// a hiccup in the Wi-Fi it skips to the newest. Otherwise the buffer finds its own
// size. It plays up to 1.2% faster while more is waiting than unsteady Wi-Fi needs,
// and a little slower while it nearly runs dry. Nobody hears that. Each time it does
// run dry it keeps a little more from then on, up to a limit, and less again later.
//
// The sample decoding is QOA's, ported from qoa.h,
// Copyright (c) 2023 Dominic Szablewski, https://phoboslab.org, MIT license.
const RATE = 48000, MS = RATE / 1000, FRAME = 480, SLICE = 20, HEAD = 8;
const START = 40 * MS, LIMIT = 75 * MS; // wait for this much before playing: at first, and at worst
const SPARE = 12 * MS;   // what should still be there when the next packet comes
const MOST = 150 * MS;   // never let more than this wait
const SIZE = 1 << 16, MASK = SIZE - 1, FADE = 2 * MS, BLEND = 5 * MS;

const DEQ = [1, 7, 21, 45, 84, 138, 211, 304, 421, 562, 731, 928, 1157, 1419, 1715, 2048].map((s) =>
  Int32Array.from([0.75, 2.5, 4.5, 7].flatMap((d) => { const v = Math.round(s * d); return [v, -v]; })));

// decode unpacks one packet into out[0] (left) and out[1] (right).
function decode(buf, out) {
  const v = new DataView(buf);
  for (let c = 0; c < 2; c++) {
    const at = HEAD + c * 16, to = out[c], n = (i) => v.getInt16(at + 2 * i);
    let h0 = n(0), h1 = n(1), h2 = n(2), h3 = n(3), w0 = n(4), w1 = n(5), w2 = n(6), w3 = n(7);
    for (let s = 0; s * SLICE < FRAME; s++) {
      const p = HEAD + 32 + (s * 2 + c) * 8, hi = v.getUint32(p), lo = v.getUint32(p + 4), deq = DEQ[hi >>> 28];
      for (let i = 0; i < SLICE; i++) {
        const shift = 57 - 3 * i; // three bits each; one lies across the two halves
        const q = shift >= 32 ? hi >>> (shift - 32) : shift > 29 ? (hi << (32 - shift)) | (lo >>> shift) : lo >>> shift;
        const d = deq[q & 7], x = ((h0 * w0 + h1 * w1 + h2 * w2 + h3 * w3) >> 13) + d;
        const y = x < -32768 ? -32768 : x > 32767 ? 32767 : x, e = d >> 4;
        w0 += h0 < 0 ? -e : e; w1 += h1 < 0 ? -e : e; w2 += h2 < 0 ? -e : e; w3 += h3 < 0 ? -e : e;
        h0 = h1; h1 = h2; h2 = h3; h3 = y;
        to[s * SLICE + i] = y / 32768;
      }
    }
  }
}

class Player extends AudioWorkletProcessor {
  constructor() {
    super();
    this.ring = [new Float32Array(SIZE), new Float32Array(SIZE)];
    this.pcm = [new Float32Array(FRAME), new Float32Array(FRAME)];
    this.keep = START;
    this.w = 0; this.r = 0;              // written and played so far, in samples
    this.num = -1; this.sound = -1;      // of the last packet
    this.playing = false; this.ran = false; // ran: dry, in the middle of a sound perhaps
    this.gain = 0; this.old = 0; this.blend = 0; // blend: samples left of a skip's crossfade from old
    this.low = [Infinity, Infinity]; this.ticks = 0; // the least that was waiting, this second and the last
    this.count();
    this.port.onmessage = ({ data }) => {
      if (data === 'how') this.tell();
      else if (data === 'new') this.num = this.sound = -1; // another connection: its numbers start again
      else this.take(data);
    };
  }
  count() { this.sum = this.n = this.gaps = this.skips = this.lost = 0; }
  tell() {
    this.port.postMessage({ wait: this.n ? this.sum / this.n / MS : 0, n: this.n, gaps: this.gaps, skips: this.skips, lost: this.lost });
    this.count();
  }

  take(buf) {
    const v = new DataView(buf), num = v.getUint32(0), sound = v.getUint16(4);
    if (num <= this.num) return; // overtaken: its place is filled already
    if (sound === this.sound) {
      const missing = num - this.num - 1;
      this.lost += missing;
      if (this.ran) { this.gaps++; this.keep = Math.min(LIMIT, this.keep + 15 * MS); }
      else for (let i = 0; i < Math.min(missing, 5); i++) this.patch(i);
    }
    this.ran = false; this.num = num; this.sound = sound;
    decode(buf, this.pcm);
    if (this.patched) for (const pcm of this.pcm) for (let k = 0; k < FADE; k++) pcm[k] *= k / FADE;
    this.patched = false;
    this.write(this.pcm);
    if (this.w - this.r > MOST) this.skip();
  }
  write(pcm) {
    for (let c = 0; c < 2; c++) for (let i = 0; i < FRAME; i++) this.ring[c][(this.w + i) & MASK] = pcm[c][i];
    this.w += FRAME;
  }
  // patch hides a lost packet: the sound before it, backwards (so it joins without a
  // click) and fading.
  patch(i) {
    this.patched = true;
    for (const pcm of this.pcm) {
      pcm.reverse();
      for (let k = 0; k < FRAME; k++) pcm[k] *= i ? 0 : 1 - k / FRAME;
    }
    this.write(this.pcm);
  }
  skip() {
    if (this.playing) { this.skips++; this.old = this.r; this.blend = BLEND; }
    this.r = this.w - this.keep;
    this.low = [Infinity, Infinity];
  }

  process(_, [out]) {
    const len = out[0].length, [L, R] = this.ring, l = out[0], r = out[1] || out[0];
    let have = this.w - this.r;
    if (!this.playing) {
      if (have < this.keep) return true; // silence
      if (have > this.keep + FRAME) this.r = this.w - this.keep; // it was interrupted anyway: go on with the newest
      have = this.w - this.r;
      this.playing = true; this.low = [Infinity, Infinity]; this.ticks = 0;
    }
    this.sum += have * len; this.n += len;
    this.low[0] = Math.min(this.low[0], have);
    if ((this.ticks += len) > sampleRate) { this.ticks = 0; this.low = [Infinity, this.low[0]]; this.keep = Math.max(START, this.keep - MS); }
    const spare = Math.min(...this.low) - SPARE - (this.keep - START) / 2;
    const step = (RATE / sampleRate) * (1 + Math.max(-0.005, Math.min(0.012, spare / (2 * RATE))));
    for (let i = 0; i < len; i++) {
      have = this.w - this.r - 1;
      if (have <= 0) { this.playing = false; this.ran = true; this.gain = 0; break; }
      const want = Math.min(1, have / FADE); // fades out as it runs dry
      this.gain += Math.max(-2 / FADE, Math.min(1 / FADE, want - this.gain));
      let a = at(L, this.r), b = at(R, this.r);
      if (this.blend > 0) {
        const k = this.blend-- / BLEND;
        a += (at(L, this.old) - a) * k; b += (at(R, this.old) - b) * k;
        this.old += step;
      }
      l[i] = a * this.gain; r[i] = b * this.gain;
      this.r += step;
    }
    return true;
  }
}
// at reads between two samples.
function at(ring, pos) {
  const i = Math.floor(pos), f = pos - i, a = ring[i & MASK];
  return a + (ring[(i + 1) & MASK] - a) * f;
}
registerProcessor('player', Player);
