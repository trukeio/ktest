// The widgets a rack of services is made of, and the faceplate a box can be
// drawn as. They only show, so none of them needs a lease or the arming, and
// like every widget they draw from the store in the rack's one frame loop.
//
// A service's numbers come in all sizes — bytes, bytes a second, seconds of
// uptime, a percentage — so these say them as a person would, by the channel's
// unit: 248 GB, 24 MB/s, 12d 4h, 38 %.

import { LitElement, html, svg, nothing } from "lit";
import { lowerBound, type Store } from "./store.ts";
import type { Latest } from "./messages.ts";
import type { Drawable } from "./widgets.ts";
import type { Info } from "./panel.ts";

/** human is a value as a person would say it, by its unit. */
export function human(v: Latest | undefined, unit = ""): string {
  if (v === undefined) return "—";
  if (typeof v !== "number") return String(v);
  if (!Number.isFinite(v)) return "—";
  switch (unit) {
    case "B":
      return bytes(v);
    case "B/s":
      return `${bytes(v)}/s`;
    case "s":
      return duration(v);
    case "%":
      return `${short(v)} %`;
    case "":
      return short(v);
  }
  return `${short(v)} ${unit}`;
}

/** short is a number in at most four significant digits, with k, M, G past a thousand. */
export function short(v: number): string {
  const a = Math.abs(v);
  if (a >= 1e9) return `${Number((v / 1e9).toPrecision(3))}G`;
  if (a >= 1e6) return `${Number((v / 1e6).toPrecision(3))}M`;
  if (a >= 1e4) return `${Number((v / 1e3).toPrecision(3))}k`;
  if (Number.isInteger(v)) return String(v);
  return String(Number(v.toPrecision(a >= 100 ? 4 : 3)));
}

function bytes(v: number): string {
  const units = ["B", "KB", "MB", "GB", "TB", "PB"];
  let i = 0;
  let x = Math.abs(v);
  while (x >= 1024 && i < units.length - 1) {
    x /= 1024;
    i++;
  }
  const n = x >= 100 || i === 0 ? Math.round(x) : Number(x.toPrecision(3));
  return `${v < 0 ? "-" : ""}${n} ${units[i]}`;
}

function duration(s: number): string {
  if (s < 60) return `${Math.floor(s)}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ${Math.floor(s % 60)}s`;
  const h = Math.floor(m / 60);
  if (h < 24) return `${h}h ${m % 60}m`;
  return `${Math.floor(h / 24)}d ${h % 24}h`;
}

function num(v: Latest | undefined): number | undefined {
  return typeof v === "number" && Number.isFinite(v) ? v : undefined;
}

/** fill is where v sits between min and max, 0 to 1, and never off the ends. */
function fill(v: number, min: number, max: number): number {
  return max > min ? Math.min(1, Math.max(0, (v - min) / (max - min))) : 0;
}

/** Each sparkline's path is laid in a box of this many units, and stretched to fit. */
const SW = 100;
const SH = 30;

/**
 * spark is the path of a channel's last `window` seconds, scaled to its own
 * range, and the area under it; "" while there is too little to draw.
 */
function spark(store: Store, channel: string, window: number): { line: string; area: string } {
  const s = store.series.get(channel)?.view();
  if (!s || s.t.length < 2) return { line: "", area: "" };
  const end = s.t[s.t.length - 1];
  // Less than a window's worth is drawn across the whole width, rather than
  // squeezed into the right-hand part of it until the window fills.
  const from = Math.max(end - window, s.t[0]);
  const span = end - from || 1;
  const i0 = Math.max(0, lowerBound(s.t, from) - 1);
  let lo = Infinity;
  let hi = -Infinity;
  for (let i = i0; i < s.v.length; i++) {
    const v = s.v[i];
    if (!Number.isFinite(v)) continue;
    if (v < lo) lo = v;
    if (v > hi) hi = v;
  }
  if (!Number.isFinite(lo)) return { line: "", area: "" };
  // A flat line sits a third of the way up rather than on the floor, where
  // it would read as zero.
  if (hi - lo < 1e-12) {
    hi = lo + 1;
    lo = lo - 0.5;
  }
  let d = "";
  for (let i = i0; i < s.t.length; i++) {
    const v = s.v[i];
    if (!Number.isFinite(v)) continue;
    const x = (Math.max(0, s.t[i] - from) / span) * SW;
    const y = SH - 2 - ((v - lo) / (hi - lo)) * (SH - 4);
    d += `${d ? "L" : "M"}${x.toFixed(1)} ${y.toFixed(1)}`;
  }
  if (!d) return { line: "", area: "" };
  const first = d.slice(1, d.indexOf(" "));
  return { line: d, area: `${d}L${SW} ${SH}L${first} ${SH}Z` };
}

/** A tile: what a channel is now, large, over a sparkline of its last minute. */
export class TileElement extends LitElement implements Drawable {
  static properties = { channel: { type: String }, label: { type: String }, window: { type: Number } };
  declare channel: string;
  declare label: string;
  declare window: number;
  declare store: Store;

  createRenderRoot() {
    return this;
  }

  render() {
    return html`<div class="title">${this.label || this.channel}</div>
      <div class="value">—</div>
      <svg class="spark" viewBox="0 0 ${SW} ${SH}" preserveAspectRatio="none">
        <path class="area" d="" />
        <path class="line" d="" vector-effect="non-scaling-stroke" />
      </svg>`;
  }

  draw() {
    const value = this.querySelector(".value");
    if (!value) return;
    const info = this.store.channels.get(this.channel);
    this.classList.toggle("unresolved", !info);
    value.textContent = info ? human(this.store.latest.get(this.channel), info.unit) : "—";
    const { line, area } = spark(this.store, this.channel, this.window || 60);
    this.querySelector(".line")!.setAttribute("d", line);
    this.querySelector(".area")!.setAttribute("d", area);
  }
}

/**
 * A bar: how full something is. It fills to a fixed scale, or to a second
 * channel when the total is itself measured — connections of the most
 * allowed, memory of its limit — and says both numbers.
 */
export class BarElement extends LitElement implements Drawable {
  static properties = {
    channel: { type: String },
    channels: { type: Array },
    label: { type: String },
    min: { type: Number },
    max: { type: Number },
  };
  declare channel: string;
  declare channels: string[];
  declare label: string;
  declare min: number;
  declare max: number;
  declare store: Store;

  createRenderRoot() {
    return this;
  }

  private value(): string {
    return this.channels?.length ? this.channels[0] : this.channel;
  }

  render() {
    return html`<div class="title">${this.label || this.value()}</div>
      <div class="value">—</div>
      <div class="row"><div class="track"><div class="fill"></div></div><span class="pct"></span></div>`;
  }

  draw() {
    const value = this.querySelector(".value");
    const bar = this.querySelector<HTMLElement>(".fill");
    const pct = this.querySelector(".pct");
    if (!value || !bar || !pct) return;
    const name = this.value();
    const info = this.store.channels.get(name);
    const v = num(this.store.latest.get(name));
    let lo = this.min ?? 0;
    let hi = this.max ?? 100;
    let text = info ? human(v, info.unit) : "—";
    if (this.channels?.length === 2) {
      const total = num(this.store.latest.get(this.channels[1]));
      const tinfo = this.store.channels.get(this.channels[1]);
      lo = 0;
      hi = total ?? 0;
      text = `${text} / ${total === undefined ? "—" : human(total, tinfo?.unit ?? info?.unit)}`;
    } else if (lo === 0 && hi === 0) hi = 100;
    const f = v === undefined ? 0 : fill(v, lo, hi);
    value.textContent = text;
    bar.style.width = `${(f * 100).toFixed(1)}%`;
    pct.textContent = v === undefined || hi <= lo ? "" : `${Math.round(f * 100)}%`;
    this.classList.toggle("unresolved", !info);
    this.classList.toggle("high", f >= 0.9);
  }
}

/** A ring: a percentage of a scale, as a dial without a needle. */
export class RingElement extends LitElement implements Drawable {
  static properties = { channel: { type: String }, label: { type: String }, min: { type: Number }, max: { type: Number } };
  declare channel: string;
  declare label: string;
  declare min: number;
  declare max: number;
  declare store: Store;

  /** The ring's circumference, for the dash that shows part of it. */
  private static readonly C = 2 * Math.PI * 40;

  createRenderRoot() {
    return this;
  }

  render() {
    return html`<div class="title">${this.label || this.channel}</div>
      <svg class="ring" viewBox="0 0 100 100">
        <circle class="track" cx="50" cy="50" r="40" />
        <circle class="arc" cx="50" cy="50" r="40" stroke-dasharray="0 999" transform="rotate(-90 50 50)" />
        <text class="pct" x="50" y="50" text-anchor="middle" dominant-baseline="central">—</text>
      </svg>`;
  }

  draw() {
    const arc = this.querySelector(".arc");
    const pct = this.querySelector(".pct");
    if (!arc || !pct) return;
    const info = this.store.channels.get(this.channel);
    const v = num(this.store.latest.get(this.channel));
    const lo = this.min ?? 0;
    const hi = this.max || (lo === 0 ? 100 : lo + 1);
    const f = v === undefined ? 0 : fill(v, lo, hi);
    const C = RingElement.C;
    arc.setAttribute("stroke-dasharray", `${(f * C).toFixed(2)} ${C.toFixed(2)}`);
    pct.textContent = v === undefined ? "—" : `${Math.round(f * 100)}%`;
    this.classList.toggle("unresolved", !info);
    this.classList.toggle("high", f >= 0.9);
  }
}

/** Lamps: a column of named lights, each lit while its channel is true or non-zero. */
export class LampsElement extends LitElement implements Drawable {
  static properties = { channels: { type: Array }, label: { type: String } };
  declare channels: string[];
  declare label: string;
  declare store: Store;

  createRenderRoot() {
    return this;
  }

  render() {
    // A lamp is named by its field, the last part of its channel: a service's
    // probes are SQL, HTTP or AMQP, and the service is the box's already.
    return html`${this.label ? html`<div class="title">${this.label}</div>` : nothing}
      <ul>
        ${(this.channels ?? []).map((c) => html`<li data-channel=${c}><span class="lamp"></span>${c.slice(c.lastIndexOf(".") + 1)}</li>`)}
      </ul>`;
  }

  draw() {
    for (const li of this.querySelectorAll<HTMLElement>("li")) {
      const c = li.dataset.channel!;
      const v = this.store.latest.get(c);
      const on = v === true || (typeof v === "number" && v !== 0);
      li.classList.toggle("on", on);
      li.classList.toggle("off", v !== undefined && !on);
      li.classList.toggle("unresolved", !this.store.channels.has(c));
    }
  }
}

/** tone is the colour a status word is shown in: good, busy, bad, or none. */
export function tone(status: string): "good" | "busy" | "bad" | "" {
  const s = status.toLowerCase();
  if (/^(running|healthy|ok|up|online|live)\b/.test(s)) return "good";
  if (/^(starting|restarting|created|paused|removing|degraded)\b/.test(s)) return "busy";
  if (/^(unhealthy|exited|dead|down|stopped|offline|error|failed)\b/.test(s)) return "bad";
  return "";
}

/**
 * A faceplate's strip: the icon, what the box is called and what it is, its
 * status as a coloured dot and a word, and a few labelled values under it.
 * Every value is a channel, drawn from the frame loop like any other.
 */
export class FaceElement extends LitElement implements Drawable {
  declare store: Store;
  declare label: string;
  declare subtitle: string;
  declare icon: string;
  declare status: string;
  declare info: Info[];

  createRenderRoot() {
    return this;
  }

  render() {
    return html`<div class="ident">
        <span class="icon" data-icon=${this.icon || "box"}>${icon(this.icon)}</span>
        <span class="names"><span class="label">${this.label}</span><span class="subtitle">${this.subtitle ?? ""}</span></span>
      </div>
      <div class="facts">
        ${this.status ? html`<div class="status"><span class="dot"></span><span class="word">—</span></div>` : nothing}
        <dl>
          ${(this.info ?? []).map((f) => html`<dt>${f.label}:</dt><dd data-channel=${f.channel}>—</dd>`)}
        </dl>
      </div>`;
  }

  draw() {
    if (this.status) {
      const v = this.store.latest.get(this.status);
      const word = v === undefined ? "unknown" : String(v);
      const st = this.querySelector(".status");
      if (st) {
        st.querySelector(".word")!.textContent = word;
        st.className = `status ${tone(word)}`;
      }
    }
    for (const dd of this.querySelectorAll<HTMLElement>("dd")) {
      const c = dd.dataset.channel!;
      dd.textContent = human(this.store.latest.get(c), this.store.channels.get(c)?.unit);
    }
  }
}

// The icons a faceplate can show, as 24-unit strokes: a small set that covers
// the services a rack usually holds, and a box for anything else.
const ICONS: Record<string, string> = {
  database:
    "M4 6c0-1.7 3.6-3 8-3s8 1.3 8 3-3.6 3-8 3-8-1.3-8-3zM4 6v12c0 1.7 3.6 3 8 3s8-1.3 8-3V6M4 12c0 1.7 3.6 3 8 3s8-1.3 8-3",
  web: "M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zM3 12h18M12 3c2.5 2.5 3.8 5.5 3.8 9s-1.3 6.5-3.8 9c-2.5-2.5-3.8-5.5-3.8-9S9.5 5.5 12 3z",
  queue: "M5 5h3M5 5v14h3M19 5h-3M19 5v14h-3M10 8h4v8h-4z",
  cache: "M13 2L4 14h7l-1 8 9-12h-7z",
  storage: "M5 7l1.5 13h11L19 7M4 7h16M8 7c0-2.2 1.8-4 4-4s4 1.8 4 4",
  folder: "M3 6h6l2 2h10v11H3z",
  server: "M4 4h16v6H4zM4 14h16v6H4zM8 7h.01M8 17h.01",
  cpu: "M7 7h10v10H7zM10 10h4v4h-4zM9 3v4M15 3v4M9 17v4M15 17v4M3 9h4M3 15h4M17 9h4M17 15h4",
  gear: "M12 9a3 3 0 1 0 0 6 3 3 0 0 0 0-6zM12 2v3M12 19v3M4.2 4.2l2.1 2.1M17.7 17.7l2.1 2.1M2 12h3M19 12h3M4.2 19.8l2.1-2.1M17.7 6.3l2.1-2.1",
  box: "M3 7l9-4 9 4v10l-9 4-9-4zM3 7l9 4 9-4M12 11v10",
};

/** icon is a named icon's drawing; an unknown name is drawn as a box. */
export function icon(name: string | undefined) {
  return svg`<svg viewBox="0 0 24 24" aria-hidden="true"><path d=${ICONS[name ?? ""] ?? ICONS.box} /></svg>`;
}

customElements.define("ktest-tile", TileElement);
customElements.define("ktest-bar", BarElement);
customElements.define("ktest-ring", RingElement);
customElements.define("ktest-lamps", LampsElement);
customElements.define("ktest-face", FaceElement);
