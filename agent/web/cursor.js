// The PC's mouse pointer, drawn by the phone so that it moves with the finger
// instead of one video delay later. Loaded before app.js.
'use strict';

// PointerModel works out where the pointer is: where the PC last said it was,
// plus the moves sent since that the PC hadn't seen by then. As the PC does the
// same sums, its answers normally change nothing. When they do (somebody uses the
// PC's own mouse, an app moved the pointer), it glides there. Pixels of the PC's
// screen; no page or browser in here, so it can be tested on its own.
class PointerModel {
  constructor() { this.reset(); }
  reset() {
    this.i = 0;       // newest message from the PC
    this.known = null; // what it said
    this.moves = [];  // sent, not in there yet: { n, dx, dy, at }
    this.x = this.y = 0; // with those moves
    this.ex = this.ey = this.et = 0; // still to glide, and since when
  }
  step(m) {
    const k = this.known, b = k.b;
    if (m.at) { this.x = Math.floor(m.at[0] * (k.w - 1) + 0.5); this.y = Math.floor(m.at[1] * (k.h - 1) + 0.5); m = { dx: 0, dy: 0 }; }
    this.x = Math.min(b[2] - 1, Math.max(b[0], this.x + m.dx)); // stops at the edge, like on the PC
    this.y = Math.min(b[3] - 1, Math.max(b[1], this.y + m.dy));
  }
  // moved: message n went to the PC, with a distance, or a place (0..1) that replaces it.
  moved(n, dx, dy, at) {
    if (!this.known) return;
    const m = { n, dx, dy, at }, last = this.moves[this.moves.length - 1];
    if (at) this.ex = this.ey = 0; // the pointer goes exactly there
    this.step(m);
    if (this.moves.length < 600) this.moves.push(m);
    else if (at) this.moves[this.moves.length - 1] = m;
    else { last.n = n; last.dx += dx; last.dy += dy; } // a very long gap: keep the sum
  }
  // heard: the PC says where the pointer is. False for one that came late.
  heard(m, t) {
    if (m.i <= this.i) return false;
    const was = this.known && this.known.s ? this.shown(t) : null;
    this.i = m.i; this.known = m;
    this.moves = this.moves.filter((v) => v.n > m.n);
    this.x = m.x; this.y = m.y;
    for (const v of this.moves) this.step(v);
    const ex = was ? was[0] - this.x : 0, ey = was ? was[1] - this.y : 0, far = Math.hypot(ex, ey);
    const glide = far >= 1 && far < m.w / 6; // further is a jump on the PC too
    this.ex = glide ? ex : 0; this.ey = glide ? ey : 0; this.et = t;
    return true;
  }
  // shown is where to draw it at time t (ms): [x, y, still gliding].
  shown(t) {
    const k = this.ex || this.ey ? Math.exp(-(t - this.et) / 30) : 0;
    const ex = this.ex * k, ey = this.ey * k, gliding = Math.hypot(ex, ey) > 0.5;
    if (!gliding) { this.ex = this.ey = 0; return [this.x, this.y, false]; }
    return [this.x + ex, this.y + ey, true];
  }
  // spot is where the pointer is on the streamed monitor, or null if it isn't
  // there. Only the PC's word takes it off: a move past the edge may just stop there.
  spot(t) {
    const k = this.known;
    if (!k || !k.s) return null;
    const on = (x, y) => x >= 0 && y >= 0 && x < k.w && y < k.h;
    let [x, y, gliding] = this.shown(t);
    if (!on(k.x, k.y) && !on(this.x, this.y)) return null;
    x = Math.min(k.w - 1, Math.max(0, x)); y = Math.min(k.h - 1, Math.max(0, y));
    return { x, y, gliding };
  }
}

// PointerView puts it on the page, over the video.
const KEEP_SHAPES = 64; // the PC counts on this many (cursor.go)
class PointerView {
  // place: the picture on the page now, { x, y, w }. onMove: told where the pointer is, 0..1.
  constructor(canvas, place, onMove) {
    this.canvas = canvas; this.place = place; this.onMove = onMove;
    this.model = new PointerModel(); this.shapes = new Map();
    this.drawn = null; this.raf = 0; this.last = ''; this.off = false; this.css = '';
  }
  reset() { this.model.reset(); this.shapes.clear(); this.drawn = null; this.last = ''; this.draw(); }
  hide(on) { this.off = on; this.draw(); }
  // The PC sends each picture once, over the channel that keeps the order.
  shape(m) {
    const img = new Image(), s = { hx: m.hx, hy: m.hy, k: m.k, img, ready: false };
    this.shapes.set(m.id, s);
    if (this.shapes.size > KEEP_SHAPES) this.shapes.delete(this.shapes.keys().next().value);
    img.onload = () => { s.ready = true; this.draw(); };
    img.src = 'data:image/png;base64,' + m.png;
  }
  heard(m) { if (this.model.heard(m, performance.now())) this.draw(); }
  moved(n, dx, dy, at) { this.model.moved(n, dx, dy, at); this.draw(); }
  get waiting() { return this.model.moves.length > 0; } // moves the PC hasn't confirmed
  // here: where the user sees the pointer, 0..1, or null if they don't.
  here() {
    const p = this.css && this.model.spot(performance.now()), k = this.model.known;
    return p ? [Math.round(p.x) / (k.w - 1), Math.round(p.y) / (k.h - 1)] : null;
  }
  // follow says again where it is, for a view that wants to know from now on.
  follow() { this.last = ''; this.draw(); }
  draw() {
    const p = this.off ? null : this.model.spot(performance.now()), k = this.model.known;
    if (p) {
      const at = p.x + ',' + p.y;
      if (at !== this.last) { this.last = at; this.onMove(p.x / (k.w - 1), p.y / (k.h - 1)); } // may move the picture
    }
    // A picture still on its way: go on with the last one for a moment.
    const s = p && this.shapes.get(k.s);
    if (s && s.ready && s !== this.drawn) {
      this.drawn = s;
      this.canvas.width = s.img.width; this.canvas.height = s.img.height;
      this.canvas.getContext('2d').drawImage(s.img, 0, 0);
    }
    let css = '';
    if (p && this.drawn) {
      const v = this.place(), z = v.w / k.w, d = this.drawn;
      css = `translate(${v.x + z * (p.x + 0.5 - d.k * (d.hx + 0.5))}px, ${v.y + z * (p.y + 0.5 - d.k * (d.hy + 0.5))}px) scale(${z * d.k})`;
    }
    if (css !== this.css) {
      if (!css !== !this.css) this.canvas.hidden = !css;
      if (css) this.canvas.style.transform = css;
      this.css = css;
    }
    if (p && p.gliding && !this.raf) this.raf = requestAnimationFrame(() => { this.raf = 0; this.draw(); });
  }
}
