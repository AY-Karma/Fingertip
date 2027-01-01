// Tests of web/cursor.js. `go test` runs them (TestPhonePointer), or: node cursor_test.js
'use strict';
const assert = require('assert'), fs = require('fs'), path = require('path');
const PointerModel = new Function(fs.readFileSync(path.join(__dirname, 'web/cursor.js'), 'utf8') + '; return PointerModel;')();

const W = 2560, H = 1440, ALL = [0, 0, W, H];
const msg = (i, n, x, y, more) => ({ i, n, x, y, s: 1, b: ALL, w: W, h: H, ...more });
const start = (x = 500, y = 500, more) => { const m = new PointerModel(); m.heard(msg(1, 0, x, y, more), 0); return m; };
const at = (m, x, y, t = 1e9) => assert.deepStrictEqual(m.shown(t).slice(0, 2), [x, y]);

const tests = {
  'moves show at once, and the answer changes nothing'() {
    const m = start();
    m.moved(1, 10, 0, null); m.moved(2, 5, -5, null); at(m, 515, 495, 0);
    m.heard(msg(2, 1, 510, 500), 20); at(m, 515, 495, 20);
    m.heard(msg(3, 2, 515, 495), 40); at(m, 515, 495, 40);
    assert.strictEqual(m.moves.length, 0);
  },
  'nothing is guessed before the PC has said where it is'() {
    const m = new PointerModel();
    m.moved(1, 10, 0, null);
    assert.strictEqual(m.spot(0), null);
    m.heard(msg(1, 1, 510, 500), 0); at(m, 510, 500);
  },
  'late and repeated answers are ignored'() {
    const m = start();
    m.heard(msg(3, 0, 600, 500), 0);
    assert.strictEqual(m.heard(msg(2, 0, 550, 500), 1), false);
    assert.strictEqual(m.heard(msg(3, 0, 600, 500), 1), false);
    at(m, 600, 500);
  },
  'moved at the PC: glides there, keeping the moves on their way'() {
    const m = start();
    m.moved(1, 10, 0, null);
    m.heard(msg(2, 0, 560, 500), 100); // 60 to the right of what was known, without move 1
    at(m, 510, 500, 100);
    let last = 510;
    for (let t = 104; t < 400; t += 8) { const [x] = m.shown(t); assert(x >= last && x <= 570); last = x; }
    at(m, 570, 500, 400);
  },
  'moving on while it glides stays smooth'() {
    const m = start();
    m.heard(msg(2, 0, 600, 500), 0);
    const [x] = m.shown(10);
    m.moved(1, 7, 0, null);
    assert(Math.abs(m.shown(10)[0] - x - 7) < 1e-9);
  },
  'a jump on the PC is a jump here'() { const m = start(); m.heard(msg(2, 0, 2000, 500), 0); at(m, 2000, 500, 0); },
  'stops at the edges, and comes back from them at once'() {
    const m = start(2550, 500);
    m.moved(1, 100, 0, null); at(m, 2559, 500, 0);
    m.moved(2, -4, 0, null); at(m, 2555, 500, 0);
    m.heard(msg(2, 1, 2559, 500), 5); at(m, 2555, 500, 5);
  },
  'an app that keeps the pointer in'() { const m = start(200, 200, { b: [100, 100, 300, 300] }); m.moved(1, 500, -500, null); at(m, 299, 100, 0); },
  'Touch mode puts it on the pixel the PC picks'() {
    const m = start(); m.moved(1, 0, 0, [0.25, 1]); at(m, 640, 1439, 0); m.moved(2, 3, 0, null); at(m, 643, 1439, 0);
  },
  'other monitors: gone only when the PC says so'() {
    const wide = { b: [-1920, 0, W, H] }, m = start(5, 500, wide);
    m.moved(1, -50, 0, null); assert.strictEqual(m.spot(0).x, 0); // maybe it stops there
    m.heard(msg(2, 1, -45, 500, wide), 50); assert.strictEqual(m.spot(50), null);
    m.moved(2, 60, 0, null); assert.strictEqual(m.spot(50).x, 15);
  },
  'hidden, and shown again somewhere else without a glide'() {
    const m = start(); m.heard(msg(2, 0, 500, 500, { s: 0 }), 0); assert.strictEqual(m.spot(0), null);
    m.heard(msg(3, 0, 600, 500), 10); at(m, 600, 500, 10);
  },
  'a very long gap keeps the sum'() {
    const m = start(100, 100);
    for (let n = 1; n <= 2000; n++) m.moved(n, 1, 0, null);
    at(m, 2100, 100); assert(m.moves.length <= 600);
    m.heard(msg(2, 300, 400, 100), 0); at(m, 2100, 100, 0);
    m.heard(msg(3, 2000, 2100, 100), 0); at(m, 2100, 100, 0); assert.strictEqual(m.moves.length, 0);
  },
  // Both ends with a bad link in between: lost, late and swapped packets, and a gap.
  'on a bad link the finger alone moves it'() {
    let seed = 7; const rnd = () => (seed = (seed * 48271) % 2147483647) / 2147483647;
    for (let round = 0; round < 40; round++) {
      const m = start(1280, 720), bumps = round % 2 === 1; // in every other round someone also bumps the PC's mouse
      const pc = { x: 1280, y: 720, n: 0, tx: 0, ty: 0 }, up = [], down = [];
      let n = 0, tx = 0, ty = 0, i = 1, x = 1280, y = 720, bumped = -1e9;
      const lost = (t) => t > 3000 && t < 4000 || rnd() < 0.1, late = () => 5 + rnd() * 150;
      for (let t = 0; t < 8000; t += 8) {
        if (t < 6000) {
          const dx = Math.round(rnd() * 30 - 15), dy = Math.round(rnd() * 20 - 10);
          n++; tx += dx; ty += dy; m.moved(n, dx, dy, null); x += dx; y += dy;
        }
        if (!lost(t)) up.push({ t: t + late(), n, tx, ty }); // repeated until it's there, as app.js does
        for (const p of up.filter((p) => p.t <= t)) if (p.n > pc.n) { pc.x += p.tx - pc.tx; pc.y += p.ty - pc.ty; pc.n = p.n; pc.tx = p.tx; pc.ty = p.ty; }
        if (bumps && t === 1000) { pc.x += 90; x += 90; bumped = t; }
        if (t % 32 === 0 && !lost(t)) down.push({ t: t + late(), m: msg(++i, pc.n, pc.x, pc.y) });
        for (const d of down.filter((d) => d.t <= t)) m.heard(d.m, t);
        for (const q of [up, down]) for (let k = q.length - 1; k >= 0; k--) if (q[k].t <= t) q.splice(k, 1);
        if (t - bumped > 700 || bumped < 0) at(m, x, y, t); // exactly under the finger, all the time
      }
      assert.deepStrictEqual([pc.x, pc.y], [x, y]); at(m, x, y); // both ends agree
      assert.strictEqual(m.moves.length, 0);
    }
  },
};
let failed = 0;
for (const [name, run] of Object.entries(tests)) {
  try { run(); } catch (e) { failed++; console.log(`FAIL ${name}\n${e.stack}`); }
}
console.log(`${Object.keys(tests).length - failed} passed, ${failed} failed`);
process.exit(failed ? 1 : 0);
