// The logic analyzer widget: the last capture, a lane an input, with the
// buttons that take one and the settings it is taken with. Like the multimeter
// it is bound to the instrument, la1, whose channels are a layout ktestd gives
// every analyzer:
//
//	la1.capture.run / rate / pre / length  .set and .applied, and .state
//	la1.trigger.d<N>                       .set and .applied
//
// The capture is the rack's picture of it (picture.ts). The wheel zooms about
// the pointer, dragging moves along, a double click shows it whole, and an
// input under the pointer is measured. An input something is decoded from has a
// taller lane, with what was read written under its trace.

import { LitElement, html, nothing } from "lit";
import type { Store } from "./store.ts";
import type { Control } from "./control.ts";
import { format, type Drawable } from "./widgets.ts";
import { BUSY, HIGH, duration, measure, noteAt, segments, step, type Note, type Picture } from "./picture.ts";

const LANES = ["#76b7b2", "#f28e2b", "#59a14f", "#edc948", "#4e79a7", "#b07aa1", "#e15759", "#9aa4b2"];
const AXIS = 20; // the height of the time axis under the lanes, in pixels; style.css has it too

const STRIP: number = 0.8; // what a decoded input's lane has besides, as a part of a lane

const CONDITIONS = [
  { value: 0, label: "–", title: "no part in the trigger" },
  { value: 1, label: "0", title: "low" },
  { value: 2, label: "1", title: "high" },
  { value: 3, label: "↑", title: "rises" },
  { value: 4, label: "↓", title: "falls" },
  { value: 5, label: "↕", title: "rises or falls" },
];

const RATES = [24e6, 12e6, 8e6, 6e6, 4e6, 3e6, 2e6, 1e6, 500e3, 250e3, 200e3, 100e3, 50e3, 25e3, 20e3];
const LENGTHS = [1e-3, 2e-3, 5e-3, 0.01, 0.02, 0.05, 0.1, 0.2, 0.5, 1, 2, 5, 10, 30, 60];
const PRES = [0, 1e-4, 1e-3, 1e-2, 0.1, 1];

const rateLabel = (v: number) => (v >= 1e6 ? `${format(v / 1e6)} MS/s` : `${format(v / 1e3)} kS/s`);

const ENDS: Record<string, string> = {
  stopped: "stopped",
  overrun: "cut short: the host did not keep up",
  full: "cut short: more changes than are kept",
};

type Setting = "rate" | "length" | "pre";

export class LogicElement extends LitElement implements Drawable {
  static properties = { channel: { type: String }, label: { type: String }, lanes: { type: Number }, names: { type: Array }, decoders: { type: Array } };
  declare channel: string;
  declare label: string;
  declare lanes: number;
  declare names: string[];
  declare decoders: string[];
  declare store: Store;
  declare control: Control;

  private canvas?: HTMLCanvasElement;
  private resize?: ResizeObserver;
  private shown?: Picture;
  private view?: { from: number; to: number }; // undefined shows the capture whole
  private pointer?: { x: number; y: number };
  private dragged?: { x: number; from: number; to: number };
  private dirty = true;
  private error = "";

  constructor() {
    super();
    this.lanes = 8;
    this.names = [];
    this.decoders = [];
  }

  /** decoded is what is decoded from an input: "uart 115200:8N1", or nothing. */
  private decoded(ch: number): string {
    return this.decoders
      .filter((d) => d.split(":")[1] === `d${ch}`)
      .map((d) => d.replace(/:d\d+:/, " "))
      .join(", ");
  }

  createRenderRoot() {
    return this;
  }

  render() {
    const pick = (what: Setting, title: string) =>
      html`<label>${title}<select class=${what} @change=${(e: Event) => this.choose(`capture.${what}`, e)}></select></label>`;
    return html`<div class="title">${this.label || this.channel}</div>
      <div class="bar">
        <button class="once" @click=${() => this.send("capture.run", 1)}>Capture</button>
        <button class="repeat" @click=${() => this.send("capture.run", 2)}>Repeat</button>
        <button class="stop" @click=${() => this.send("capture.run", 0)}>Stop</button>
        <span class="state"></span>
        ${pick("rate", "Rate")} ${pick("length", "Length")} ${pick("pre", "Before trigger")}
        <span class="zoom">
          <button title="Zoom out" @click=${() => this.zoom(2)}>−</button>
          <button title="Zoom in" @click=${() => this.zoom(0.5)}>+</button>
          <button title="Show the whole capture" @click=${() => this.fit()}>Fit</button>
        </span>
      </div>
      <div class="scope">
        <div class="lanes">
          ${Array.from({ length: this.lanes }, (_, ch) => {
            const name = this.names[ch];
            const what = this.decoded(ch);
            return html`<div class="lane" style=${what ? `flex-grow: ${1 + STRIP}` : ""}
              title=${`input ${ch}${name ? `: ${name}` : ""}${what ? `, ${what}` : ""}`}>
              <span class="name" style="color:${LANES[ch % 8]}">${name || `d${ch}`}</span>
              ${name ? html`<span class="ch">d${ch}</span>` : nothing}
              <select class="cond" data-ch=${ch} aria-label=${`trigger on input ${ch}`}
                @change=${(e: Event) => this.choose(`trigger.d${ch}`, e)}>
                ${CONDITIONS.map((c) => html`<option value=${c.value} title=${c.title}>${c.label}</option>`)}
              </select>
            </div>`;
          })}
        </div>
        <div class="trace"><canvas></canvas></div>
      </div>
      <div class="detail"></div>`;
  }

  firstUpdated() {
    const host = this.querySelector<HTMLElement>(".trace")!;
    this.canvas = this.querySelector("canvas")!;
    this.resize = new ResizeObserver(() => (this.dirty = true));
    this.resize.observe(host);
    const c = this.canvas;
    const place = (e: PointerEvent | WheelEvent) => {
      const r = c.getBoundingClientRect();
      return { x: e.clientX - r.left, y: e.clientY - r.top };
    };
    c.addEventListener(
      "wheel",
      (e) => {
        e.preventDefault();
        this.zoom(Math.exp(Math.max(-1, Math.min(1, e.deltaY / 200))), place(e).x);
      },
      { passive: false },
    );
    c.addEventListener("pointerdown", (e) => {
      const w = this.window();
      if (!w || e.button !== 0) return;
      c.setPointerCapture(e.pointerId);
      this.dragged = { x: place(e).x, ...w };
    });
    c.addEventListener("pointermove", (e) => {
      this.pointer = place(e);
      this.dirty = true;
      const d = this.dragged;
      if (!d) return;
      const by = ((d.x - this.pointer.x) * (d.to - d.from)) / Math.max(1, c.clientWidth);
      this.look(d.from + by, d.to + by);
    });
    const end = () => (this.dragged = undefined);
    c.addEventListener("pointerup", end);
    c.addEventListener("pointercancel", end);
    c.addEventListener("pointerleave", () => {
      this.pointer = undefined;
      this.dirty = true;
    });
    c.addEventListener("dblclick", () => this.fit());
  }

  disconnectedCallback() {
    super.disconnectedCallback();
    this.resize?.disconnect();
  }

  updated() {
    this.dirty = true;
  }

  private num(s: string): number | undefined {
    const v = this.store.latest.get(`${this.channel}.${s}`);
    return typeof v === "number" ? v : undefined;
  }

  private can(): boolean {
    const l = this.store.latest;
    return (
      this.control.holds(this.channel) &&
      l.get(`${this.channel}.control.armed`) === true &&
      l.get(`${this.channel}.capture.connected`) === true
    );
  }

  private choose(what: string, e: Event) {
    const el = e.target as HTMLSelectElement;
    const v = Number(el.value);
    el.blur(); // so that draw shows what is held again, whatever comes of this
    void this.send(what, v);
  }

  private async send(what: string, value: number) {
    this.error = "";
    const a = await this.control.write(`${this.channel}.${what}.set`, value);
    if (!a.ok) this.error = a.error ?? `HTTP ${a.status}`;
  }

  /** window is the times on the screen. */
  private window(): { from: number; to: number } | undefined {
    const p = this.shown;
    return p && (this.view ?? { from: p.t[0], to: p.last });
  }

  private look(from: number, to: number) {
    const p = this.shown;
    if (!p) return;
    const first = p.t[0];
    const all = p.last - first;
    // No closer than two samples, nor further than the capture.
    const span = Math.max(to - from, Math.min(all, 2 / (Number(p.params["rate"]) || 1e6)));
    if (span >= all) this.view = undefined;
    else {
      const at = Math.min(Math.max(from, first), p.last - span);
      this.view = { from: at, to: at + span };
    }
    this.dirty = true;
  }

  private zoom(by: number, x = (this.canvas?.clientWidth ?? 0) / 2) {
    const w = this.window();
    if (!w || !this.canvas) return;
    const f = x / Math.max(1, this.canvas.clientWidth);
    const at = w.from + f * (w.to - w.from);
    const span = (w.to - w.from) * by;
    this.look(at - f * span, at + (1 - f) * span);
  }

  private fit() {
    this.view = undefined;
    this.dirty = true;
  }

  draw() {
    if (!this.canvas) return;
    const info = this.store.instruments.get(this.channel);
    if (info?.lanes && info.lanes !== this.lanes) this.lanes = info.lanes;
    if (info?.names && info.names !== this.names) this.names = info.names;
    if (info?.decoders && info.decoders !== this.decoders) this.decoders = info.decoders;
    const p = this.store.pictures.get(this.channel);
    if (p !== this.shown) {
      // A capture that does not reach what was being looked at is shown whole.
      const v = this.view;
      if (v && (!p || v.from < p.t[0] || v.to > p.last)) this.view = undefined;
      this.shown = p;
      this.dirty = true;
    }
    this.controls();
    if (this.dirty) {
      this.dirty = false;
      this.paint();
    }
    this.classList.toggle("unresolved", info?.kind !== "la");
    this.classList.toggle("refused", this.error !== "");
  }

  private controls() {
    const q = <T extends Element>(s: string) => this.querySelector<T>(s)!;
    const connected = this.store.latest.get(`${this.channel}.capture.connected`) === true;
    const run = this.num("capture.run.applied") ?? 0;
    const state = connected ? (this.num("capture.state") ?? 0) : -1;
    const can = this.can();
    q<HTMLButtonElement>(".once").disabled = !can || run !== 0;
    q<HTMLButtonElement>(".repeat").disabled = !can || run === 2;
    q<HTMLButtonElement>(".stop").disabled = !can || run === 0;
    const tag = q<HTMLElement>(".state");
    const text = ["not connected", "idle", "waiting for the trigger", "capturing"][state + 1];
    if (tag.textContent !== text) tag.textContent = text;
    tag.dataset.state = String(state);

    // While one is taken, a change asked for waits for the next: what is shown
    // is what was asked for, marked as not in force yet.
    const held = (what: string): { v: number; waits: boolean } => {
      const applied = this.num(`${what}.applied`) ?? 0;
      const set = state > 0 ? this.num(`${what}.set`) : undefined;
      return { v: set ?? applied, waits: set !== undefined && set !== applied };
    };
    const fill = (what: Setting, values: number[], label: (v: number) => string) => {
      const el = q<HTMLSelectElement>(`select.${what}`);
      const { v, waits } = held(`capture.${what}`);
      const all = values.includes(v) ? values : [...values, v].sort((a, b) => a - b);
      const key = all.join();
      if (el.dataset.key !== key) {
        el.dataset.key = key;
        el.replaceChildren(...all.map((x) => new Option(label(x), String(x))));
      }
      if (document.activeElement !== el) el.value = String(v);
      el.disabled = !can;
      el.classList.toggle("waits", waits);
    };
    fill("rate", this.lanes > 8 ? RATES.filter((r) => r <= 12e6) : RATES, rateLabel);
    fill("length", LENGTHS, (v) => duration(v));
    fill("pre", PRES, (v) => duration(v));
    for (const el of this.querySelectorAll<HTMLSelectElement>("select.cond")) {
      const { v, waits } = held(`trigger.d${el.dataset.ch}`);
      if (document.activeElement !== el) el.value = String(v);
      el.disabled = !can;
      el.classList.toggle("on", v !== 0);
      el.classList.toggle("waits", waits);
    }
    const detail = q<HTMLElement>(".detail");
    const line = this.error || this.describe(connected);
    if (detail.textContent !== line) detail.textContent = line;
  }

  private describe(connected: boolean): string {
    const p = this.shown;
    if (!p) {
      const err = this.store.latest.get(`${this.channel}.capture.error`);
      if (!connected && typeof err === "string" && err) return err;
      return this.can() ? "no capture yet" : "no capture yet; take control and arm it to take one";
    }
    const parts = [
      rateLabel(Number(p.params["rate"])),
      duration(p.last - p.t[0]),
      `${p.params["changes"] ?? "?"} changes`,
    ];
    const cut = ENDS[p.params["end"] ?? ""];
    if (cut) parts.push(cut);
    if (Number(p.params["changes"]) > p.t.length) parts.push("busy stretches are merged here, not in the recording");
    if (p.params["decoded"]) {
      parts.push(p.params["decoded"]);
      const n = p.notes.reduce((sum, x) => sum + x.length, 0);
      if (Number(p.params["notes"]) > n) parts.push(`the first ${n} of them are shown`);
    }
    parts.push(`${p.triggered ? "trigger" : "start"} at ${p.at.toFixed(6)} s, or up to ${duration(Number(p.params["uncertainty"]), 1e-6)} before`);
    return parts.join(" · ");
  }

  private paint() {
    const c = this.canvas!;
    const host = c.parentElement!;
    const w = host.clientWidth;
    const h = host.clientHeight;
    const dpr = window.devicePixelRatio || 1;
    if (c.width !== Math.round(w * dpr) || c.height !== Math.round(h * dpr)) {
      c.width = Math.round(w * dpr);
      c.height = Math.round(h * dpr);
      c.style.width = `${w}px`;
      c.style.height = `${h}px`;
    }
    const ctx = c.getContext("2d")!;
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, w, h);
    const p = this.shown;
    const v = this.window();
    if (!p || !v || w < 10 || h < AXIS + 10) return;
    const { from, to } = v;
    const x = (t: number) => ((t - from) / (to - from)) * w;
    const lanes = this.layout(h);

    // The time axis, from the trigger.
    ctx.font = "11px system-ui, sans-serif";
    ctx.textBaseline = "middle";
    ctx.textAlign = "center";
    const every = step(((to - from) * 90) / w);
    ctx.lineWidth = 1;
    for (let k = Math.ceil(from / every); k * every <= to; k++) {
      const at = Math.round(x(k * every)) + 0.5;
      ctx.strokeStyle = "#2a3140";
      ctx.beginPath();
      ctx.moveTo(at, 0);
      ctx.lineTo(at, h - AXIS + 4);
      ctx.stroke();
      ctx.fillStyle = "#8b95a5";
      const text = duration(k * every, every);
      const half = ctx.measureText(text).width / 2;
      if (at - half >= 0 && at + half <= w) ctx.fillText(text, at, h - AXIS / 2 + 2);
    }

    for (let ch = 0; ch < this.lanes; ch++) {
      const { top: at, height: lane, strip } = lanes[ch];
      const top = Math.round(at + lane * 0.2) + 0.5;
      const bottom = Math.round(at + lane - lane * 0.14) + 0.5;
      ctx.strokeStyle = ctx.fillStyle = LANES[ch % 8];
      ctx.beginPath();
      let prev: { b: number; y?: number } | undefined;
      for (const s of segments(p, ch, from, to, w)) {
        if (s.state === BUSY) {
          ctx.globalAlpha = 0.55;
          ctx.fillRect(s.a, top, Math.max(1, s.b - s.a), bottom - top);
          ctx.globalAlpha = 1;
          prev = { b: s.b };
          continue;
        }
        const y = s.state === HIGH ? top : bottom;
        if (prev?.y !== undefined) ctx.lineTo(s.a, y);
        else ctx.moveTo(s.a, y);
        ctx.lineTo(s.b, y);
        prev = { b: s.b, y };
      }
      ctx.stroke();
      if (strip > 0) this.write(ctx, p.notes[ch] ?? [], v, w, at + lane, strip - 3);
    }

    if (p.triggered && from <= 0 && to >= 0) {
      ctx.save();
      ctx.strokeStyle = "#e15759";
      ctx.setLineDash([4, 3]);
      ctx.beginPath();
      ctx.moveTo(x(0), 0);
      ctx.lineTo(x(0), h - AXIS);
      ctx.stroke();
      ctx.restore();
    }
    if (this.pointer && !this.dragged) this.probe(ctx, p, v, w, h, lanes);
  }

  /** layout is where each lane is: its trace, and under it the strip for what was decoded. */
  private layout(h: number): { top: number; height: number; strip: number }[] {
    const extra = Array.from({ length: this.lanes }, (_, ch) => (this.decoded(ch) ? STRIP : 0));
    const unit = (h - AXIS) / extra.reduce((sum, x) => sum + 1 + x, 0);
    let top = 0;
    return extra.map((x) => {
      const l = { top, height: unit, strip: x * unit };
      top += (1 + x) * unit;
      return l;
    });
  }

  // write draws what was decoded from an input: a box over the time it took,
  // with as much of the text as there is room for.
  private write(ctx: CanvasRenderingContext2D, notes: Note[], v: { from: number; to: number }, w: number, top: number, height: number) {
    const px = w / (v.to - v.from);
    ctx.save();
    ctx.textAlign = "center";
    let free = -Infinity; // up to where it is drawn already
    for (let i = noteAt(notes, v.from); i < notes.length && notes[i].from < v.to; i++) {
      const n = notes[i];
      const a = Math.max(0, (n.from - v.from) * px);
      const b = Math.min(w, (n.to - v.from) * px);
      // Those too close together to tell apart make one block, a pixel at a
      // time; a fault among them still shows.
      if (b < free && !n.fault) continue;
      const wide = Math.max(1, b - a);
      free = a + wide;
      ctx.fillStyle = n.fault ? "#e15759" : "#4e79a7";
      ctx.globalAlpha = n.unsure ? 0.25 : 0.55;
      ctx.fillRect(a, top, Math.max(1, wide - (wide > 3 ? 1 : 0)), height);
      ctx.globalAlpha = 1;
      if (wide < 8 || height < 9) continue;
      const text = [n.text, n.text.split(" ")[0]].find((t) => ctx.measureText(t).width <= wide - 6);
      if (!text) continue;
      ctx.fillStyle = "#d8dee9";
      ctx.fillText(text, (a + b) / 2, top + height / 2 + 0.5);
    }
    ctx.restore();
  }

  // probe draws the pointer's time, and measures the input under it.
  private probe(ctx: CanvasRenderingContext2D, p: Picture, v: { from: number; to: number }, w: number, h: number,
    lanes: { top: number; height: number; strip: number }[]) {
    const { x, y } = this.pointer!;
    const span = v.to - v.from;
    const t = v.from + (x / w) * span;
    ctx.strokeStyle = "#8b95a5";
    ctx.beginPath();
    ctx.moveTo(x, 0);
    ctx.lineTo(x, h - AXIS);
    ctx.stroke();
    const parts = [duration(t, span / w)];
    const ch = lanes.findIndex((l) => y >= l.top && y < l.top + l.height + l.strip);
    const m = ch >= 0 ? measure(p, ch, t) : undefined;
    const notes = p.notes[ch] ?? [];
    const note = notes[noteAt(notes, t)];
    if (ch >= 0 && y >= lanes[ch].top + lanes[ch].height) {
      if (note && note.from <= t) parts.push(note.text, `takes ${duration(note.to - note.from)}`);
    } else if (m) {
      const name = this.names[ch] || `d${ch}`;
      parts.push(`${name} ${m.state === BUSY ? "busy" : m.state === HIGH ? "high" : "low"}`);
      if (m.from !== undefined && m.to !== undefined) {
        parts.push(`for ${duration(m.to - m.from)}`);
        if (m.period) {
          const hz = 1 / m.period;
          parts.push(hz >= 1e6 ? `${format(Number((hz / 1e6).toPrecision(4)))} MHz`
            : hz >= 1e3 ? `${format(Number((hz / 1e3).toPrecision(4)))} kHz` : `${format(Number(hz.toPrecision(4)))} Hz`);
        }
      }
    }
    const text = parts.join(" · ");
    const wide = ctx.measureText(text).width + 12;
    const left = x + 8 + wide > w ? Math.max(0, x - 8 - wide) : x + 8;
    const top = Math.min(Math.max(2, y - 26), h - AXIS - 20);
    ctx.fillStyle = "#0b0f14";
    ctx.fillRect(left, top, wide, 18);
    ctx.strokeStyle = "#2a3140";
    ctx.strokeRect(left + 0.5, top + 0.5, wide - 1, 17);
    ctx.fillStyle = "#d8dee9";
    ctx.textAlign = "left";
    ctx.fillText(text, left + 6, top + 9.5);
  }
}

customElements.define("ktest-logic", LogicElement);
