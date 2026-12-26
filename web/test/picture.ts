// picture checks the logic widget's reading and drawing of a capture.
//
//	node test/picture.ts FILE
//
// FILE is a rack stream with one view in it, which is printed as decoded, for
// the Go test that wrote it to compare. The rest is checked here: what is drawn
// against a look at every record, on captures made at random.

import { readFileSync } from "node:fs";
import { Reader } from "../src/logb/reader.ts";
import { BUSY, addNotes, duration, measure, noteAt, pictureOf, segments, stateAt, step, type Notes, type Picture } from "../src/picture.ts";

const fail = (what: string): never => {
  console.error(what);
  process.exit(1);
};

let notes: Notes | undefined;
const r = new Reader({
  data(b) {
    if (b.schema.meta["kind"] === "logic-notes") {
      notes = addNotes(b, notes);
      return;
    }
    const p = pictureOf(b);
    if (p) {
      console.log(JSON.stringify({
        of: p.of, run: p.run, t: [...p.t], bits: [...p.bits], busy: [...p.busy], last: p.last, triggered: p.triggered, at: p.at,
        notes: notes?.run === p.run ? notes?.notes[3] : null,
      }));
    }
  },
});
r.push(readFileSync(process.argv[2]));
if (r.broken) fail(`damaged: ${r.broken}`);

let seed = 1;
const rnd = () => (seed = (seed * 48271) % 2147483647) / 2147483647;

for (let round = 0; round < 400; round++) {
  const n = 1 + Math.floor(rnd() * 200);
  const t = new Float64Array(n);
  const bits = new Uint16Array(n);
  const busy = new Uint16Array(n);
  let at = -rnd();
  for (let i = 0; i < n; i++) {
    t[i] = at;
    at += rnd() < 0.3 ? 1e-6 + rnd() * 1e-4 : 0.01 + rnd() * 0.1;
    bits[i] = Math.floor(rnd() * 4);
    busy[i] = rnd() < 0.1 ? 1 : 0;
  }
  const p: Picture = { of: "la1", run: 1, t, bits, busy, last: at, triggered: true, at: 0, params: {}, notes: [] };
  const all = at - t[0];
  const from = t[0] - 0.1 * all + rnd() * all;
  const to = from + all * (0.001 + rnd());
  const width = 300;
  const px = width / (to - from);
  for (const ch of [0, 1]) {
    const segs = segments(p, ch, from, to, width);
    // They cover the capture's part of the window, once, in order.
    const lo = Math.max(0, (t[0] - from) * px);
    const hi = Math.min(width, (at - from) * px);
    if (hi - lo > 1e-9) {
      if (Math.abs(segs[0].a - lo) > 1e-6 || Math.abs(segs[segs.length - 1].b - hi) > 1e-6) fail(`round ${round}: ends`);
    }
    segs.forEach((s, k) => {
      if (k > 0 && (s.a !== segs[k - 1].b || s.state === segs[k - 1].state)) fail(`round ${round}: segment ${k} does not follow`);
    });
    // Every stretch of a state is drawn as that state, or as busy; and as that
    // state if it is wide enough to be seen.
    for (let i = 0; i < n; i++) {
      const a = Math.max(lo, (t[i] - from) * px);
      const b = Math.min(hi, ((i + 1 < n ? t[i + 1] : at) - from) * px);
      if (b - a < 1e-6) continue;
      const mid = (a + b) / 2;
      const s = segs.find((x) => x.a <= mid && mid <= x.b) ?? fail(`round ${round}: nothing at ${mid}`);
      const want = stateAt(p, ch, i);
      if (s.state !== want && (s.state !== BUSY || b - a >= 1)) fail(`round ${round}: record ${i} is ${want}, drawn ${s.state}`);
    }
    // The measure under the pointer, by walking the records.
    const x = t[0] + rnd() * all;
    const m = measure(p, ch, x) ?? fail(`round ${round}: no measure`);
    let k = 0;
    while (k + 1 < n && t[k + 1] <= x) k++;
    const state = stateAt(p, ch, k);
    const edges: number[] = [];
    let i0 = k;
    while (i0 > 0 && stateAt(p, ch, i0 - 1) === state) i0--;
    for (let i = i0 + 1, s = state; i < n; i++) if (stateAt(p, ch, i) !== s) { edges.push(i); s = stateAt(p, ch, i); }
    const sharp = state !== BUSY;
    const wantFrom = sharp && i0 > 0 && stateAt(p, ch, i0 - 1) !== BUSY ? t[i0] : undefined;
    const wantTo = sharp && edges.length && stateAt(p, ch, edges[0]) !== BUSY ? t[edges[0]] : undefined;
    if (m.state !== state || m.from !== wantFrom || m.to !== wantTo) fail(`round ${round}: measure`);
    const clean = wantFrom !== undefined && wantTo !== undefined && edges.length > 1 && stateAt(p, ch, edges[1]) === state;
    if (m.period !== (clean ? t[edges[1]] - t[i0] : undefined)) fail(`round ${round}: period ${m.period}`);
  }
}

const some = [[1, 2], [2, 3], [5, 6]].map(([from, to]) => ({ from, to, text: "", fault: false, unsure: false }));
for (const [x, want] of [[0, 0], [1.5, 0], [2, 1], [4, 2], [5.5, 2], [6, 3]]) {
  if (noteAt(some, x) !== want) fail(`noteAt(${x}) is ${noteAt(some, x)}, want ${want}`);
}

for (const [x, res, want] of [
  [0, 1, "0"], [0.1, 1e-4, "100 ms"], [8.68e-6, 1e-8, "8.68 µs"], [-0.002, 0.001, "-2 ms"], [1.5, 0.5, "1.5 s"],
  [0.0123456, 1e-7, "12.3456 ms"], [100e-9, 1e-9, "100 ns"], [30, 1, "30 s"],
] as [number, number, string][]) {
  const got = duration(x, res);
  if (got !== want) fail(`duration(${x}, ${res}) is ${got}, want ${want}`);
}
for (const [x, want] of [[0.9, 1], [1, 1], [1.1, 2], [3e-6, 5e-6], [7e-3, 1e-2]]) {
  if (Math.abs(step(x) / want - 1) > 1e-9) fail(`step(${x}) is ${step(x)}, want ${want}`);
}
