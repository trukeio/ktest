// A logic analyzer's capture as the rack has it (ktestd's <la>.view), and what
// is worked out from it to draw and measure. No page in here, so that a test
// can run it.

import type { Batch } from "./logb/reader.ts";

/**
 * A Picture is one capture: from each time to the next, the level of every
 * input, or that it was busy — it changed on the way, more often than was sent.
 * Times are seconds from the trigger, or from the first sample without one.
 */
export interface Picture {
  /** The analyzer: la1. */
  of: string;
  run: number;
  t: Float64Array;
  bits: Uint16Array;
  busy: Uint16Array;
  /** Where the capture ends. */
  last: number;
  triggered: boolean;
  /** The place of time 0 on the recording's timeline, in seconds. */
  at: number;
  params: Record<string, string>;
  /** What was decoded from it, by input, in order. */
  notes: Note[][];
}

/** A Note is what a decoder read on a stretch of an input. */
export interface Note {
  from: number;
  to: number;
  /** The most telling word comes first, for where there is room for no more. */
  text: string;
  /** It could not be read, or was wrong. */
  fault: boolean;
  /** It may not be where a character starts. */
  unsure: boolean;
}

/** Notes are those of one capture, which come before its picture. */
export interface Notes {
  of: string;
  run: number;
  notes: Note[][];
}

/** addNotes decodes a batch of notes, after those there are if they are of the same capture. */
export function addNotes(b: Batch, had?: Notes): Notes | undefined {
  const s = b.schema;
  const [iLen, iInput, iFault, iUnsure, iText] = ["length", "input", "fault", "unsure", "text"].map((n) =>
    s.fields.findIndex((f) => f.name === n));
  const first = Number(b.run?.params["first"]);
  if (iLen < 0 || iInput < 0 || iText < 0 || !Number.isFinite(first)) return undefined;
  const of = s.meta["of"] ?? "";
  const out = had && had.of === of && had.run === b.runId ? had : { of, run: b.runId, notes: [] };
  const tick = Number(s.axisScale) * 10 ** s.axisExp;
  for (let i = 0; i < b.count; i++) {
    // The batch's base is the capture's first sample.
    const from = first + Number(b.raw(i, s.axisField)) * tick;
    (out.notes[Number(b.value(i, iInput))] ??= []).push({
      from,
      to: from + Number(b.value(i, iLen)) * 1e-9,
      text: String(b.value(i, iText) ?? ""),
      fault: b.value(i, iFault) === true,
      unsure: b.value(i, iUnsure) === true,
    });
  }
  return out;
}

/** noteAt is the first of an input's notes that ends after x: the one there, or the next. */
export function noteAt(notes: Note[], x: number): number {
  let lo = 0;
  let hi = notes.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (notes[mid].to <= x) lo = mid + 1;
    else hi = mid;
  }
  return lo;
}

/** pictureOf decodes a view batch; undefined for one that is not what it says. */
export function pictureOf(b: Batch): Picture | undefined {
  const s = b.schema;
  const params = b.run?.params;
  const iBits = s.fields.findIndex((f) => f.name === "bits");
  const iBusy = s.fields.findIndex((f) => f.name === "busy");
  if (!params || iBits < 0 || iBusy < 0 || b.count === 0) return undefined;
  const first = Number(params["first"]);
  const last = Number(params["last"]);
  if (!Number.isFinite(first) || !Number.isFinite(last)) return undefined;
  const n = b.count;
  const t = new Float64Array(n);
  const bits = new Uint16Array(n);
  const busy = new Uint16Array(n);
  // Counted from the first record rather than from the recording's start: a
  // double has no nanoseconds to spare some days into one.
  const zero = Number(b.raw(0, s.axisField));
  const tick = Number(s.axisScale) * 10 ** s.axisExp;
  for (let i = 0; i < n; i++) {
    t[i] = first + (Number(b.raw(i, s.axisField)) - zero) * tick;
    bits[i] = Number(b.value(i, iBits));
    busy[i] = Number(b.value(i, iBusy));
  }
  return {
    of: s.meta["of"] ?? "", run: b.runId, t, bits, busy, last,
    triggered: params["triggered"] === "true", at: b.seconds(0) - first, params, notes: [],
  };
}

export const LOW = 0;
export const HIGH = 1;
/** Changed on the way, more often than was sent, or than there are pixels for. */
export const BUSY = 2;

/** stateAt is an input's state from record i to the next. */
export function stateAt(p: Picture, ch: number, i: number): number {
  return (p.busy[i] >> ch) & 1 ? BUSY : (p.bits[i] >> ch) & 1;
}

/** indexAt is the record in force at a time: the last one not after it. */
export function indexAt(p: Picture, x: number): number {
  let lo = 0;
  let hi = p.t.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (p.t[mid] <= x) lo = mid + 1;
    else hi = mid;
  }
  return Math.max(0, lo - 1);
}

/** A stretch of one state, from a to b in pixels. */
export interface Segment {
  state: number;
  a: number;
  b: number;
}

/**
 * segments is an input between two times, over a width in pixels. A stretch
 * under a pixel wide cannot be drawn as a level; it is part of a BUSY one, so
 * that a pulse too short to see is a mark and never nothing.
 */
export function segments(p: Picture, ch: number, from: number, to: number, width: number): Segment[] {
  const out: Segment[] = [];
  const px = width / (to - from);
  const lo = Math.max(from, p.t[0]);
  const hi = Math.min(to, p.last);
  if (!(hi > lo)) return out;
  const push = (state: number, a: number, b: number) => {
    const prev = out[out.length - 1];
    // The first and the last stretch run on past the edge of the window, and
    // may look short only because of it.
    const cut = a <= (lo - from) * px || b >= (hi - from) * px;
    if (state !== BUSY && b - a < 1 && !cut) state = BUSY;
    if (prev && prev.state === state) prev.b = b;
    else out.push({ state, a, b });
  };
  let i = indexAt(p, lo);
  let state = stateAt(p, ch, i);
  let start = lo;
  for (i++; i < p.t.length && p.t[i] < hi; i++) {
    const s = stateAt(p, ch, i);
    if (s === state) continue;
    push(state, (start - from) * px, (p.t[i] - from) * px);
    state = s;
    start = p.t[i];
  }
  push(state, (start - from) * px, (hi - from) * px);
  return out;
}

/** What an input is doing at a time. */
export interface Measure {
  state: number;
  /**
   * The edges around it; undefined where the capture begins or ends first, and
   * where a busy stretch does: its end is some input's change, not this one's.
   */
  from?: number;
  to?: number;
  /** From this level's start to the next of its kind, when both are edges seen. */
  period?: number;
}

export function measure(p: Picture, ch: number, x: number): Measure | undefined {
  if (x < p.t[0] || x >= p.last) return undefined;
  const at = indexAt(p, x);
  const state = stateAt(p, ch, at);
  const m: Measure = { state };
  if (state === BUSY) return m;
  let i = at;
  while (i > 0 && stateAt(p, ch, i - 1) === state) i--;
  if (i > 0 && stateAt(p, ch, i - 1) !== BUSY) m.from = p.t[i];
  let j = at + 1;
  while (j < p.t.length && stateAt(p, ch, j) === state) j++;
  // Where a busy stretch begins is a change too, but maybe not of this input.
  if (j >= p.t.length || stateAt(p, ch, j) === BUSY) return m;
  m.to = p.t[j];
  if (m.from === undefined) return m;
  let k = j + 1;
  while (k < p.t.length && stateAt(p, ch, k) === stateAt(p, ch, j)) k++;
  if (k < p.t.length && stateAt(p, ch, k) === state) m.period = p.t[k] - m.from;
  return m;
}

/** step is a round distance for marks at least so far apart: 1, 2 or 5 of a power of ten. */
export function step(least: number): number {
  const p = 10 ** Math.floor(Math.log10(least));
  for (const m of [1, 2, 5]) if (m * p >= least * (1 - 1e-9)) return m * p;
  return 10 * p;
}

const UNITS: [number, string][] = [[1, "s"], [1e-3, "ms"], [1e-6, "µs"], [1e-9, "ns"]];

/** duration writes a time in the unit it is largest in, down to a part of itself. */
export function duration(x: number, resolution = Math.abs(x) / 1000): string {
  const abs = Math.abs(x);
  if (abs < 1e-12) return "0";
  const [scale, unit] = UNITS.find(([s]) => abs >= s * (1 - 1e-9)) ?? UNITS[3];
  const digits = Math.min(9, Math.max(0, Math.ceil(-Math.log10(resolution / scale) - 1e-9)));
  const text = (x / scale).toFixed(digits);
  return `${digits > 0 ? text.replace(/\.?0+$/, "") : text} ${unit}`;
}
