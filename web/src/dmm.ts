// The multimeter widget: a TMP-610S as a front panel. It is bound to the
// instrument, dmm1, rather than to one channel, because a meter is read and
// driven as one thing — the reading, the mode it was taken in and the range,
// and the two settings that change them — and those are channels of a layout
// ktestd gives every multimeter:
//
//	dmm1.meas.display, .over, .valid, .value, .unit, .mode, .range
//	dmm1.func.mode.set / .applied, dmm1.func.range.set / .applied
//
// The reading shown is the meter's own screen text, as it sent it. The mode
// and range shown as held are the ones its reading names, never the ones
// asked for: the firmware answers OK to names it does not select.

import { LitElement, html } from "lit";
import type { Store } from "./store.ts";
import type { Control } from "./control.ts";
import type { Drawable } from "./widgets.ts";

interface Range {
  value: number;
  label: string;
}

interface Mode {
  code: number;
  name: string; // as the meter spells it
  label: string; // as the button says it
  unit: string;
  ranges: Range[];
  settable: boolean;
}

const r = (unit: string, ...xs: [number, string][]): Range[] => xs.map(([value, l]) => ({ value, label: l + unit }));
const VOLTS = r("V", [0.6, "600m"], [6, "6"], [60, "60"], [600, "600"], [1000, "1000"]);
const AC_VOLTS = r("V", [0.6, "600m"], [6, "6"], [60, "60"], [600, "600"], [750, "750"]);
const AMPS = r("A", [600e-6, "600µ"], [6000e-6, "6000µ"], [0.06, "60m"], [0.6, "600m"], [6, "6"], [10, "10"]);
const OHMS = r("Ω", [600, "600"], [6e3, "6k"], [60e3, "60k"], [600e3, "600k"], [6e6, "6M"], [60e6, "60M"]);
const FARADS = r("F", [60e-9, "60n"], [600e-9, "600n"], [6e-6, "6µ"], [60e-6, "60µ"], [600e-6, "600µ"], [6e-3, "6m"], [60e-3, "60m"]);

// The modes by the numbers ktestd records them under (package dmm).
export const MODES: Mode[] = [
  { code: 1, name: "DCV", label: "V⎓", unit: "V", ranges: VOLTS, settable: true },
  { code: 2, name: "ACV", label: "V~", unit: "V", ranges: AC_VOLTS, settable: true },
  { code: 3, name: "ACDC_V", label: "V⎓~", unit: "V", ranges: VOLTS, settable: true },
  { code: 4, name: "DCI", label: "A⎓", unit: "A", ranges: AMPS, settable: true },
  { code: 5, name: "ACI", label: "A~", unit: "A", ranges: AMPS, settable: true },
  { code: 6, name: "ACDC_I", label: "A⎓~", unit: "A", ranges: AMPS, settable: true },
  { code: 7, name: "RES", label: "Ω", unit: "Ω", ranges: OHMS, settable: true },
  { code: 8, name: "RES_ON", label: "Ω🔊", unit: "Ω", ranges: OHMS, settable: false },
  { code: 9, name: "CAP", label: "F", unit: "F", ranges: FARADS, settable: true },
  { code: 10, name: "DIODE", label: "→|", unit: "V", ranges: [], settable: true },
  { code: 11, name: "CONT", label: "🔊", unit: "Ω", ranges: [], settable: true },
  { code: 12, name: "FREQ", label: "Hz", unit: "Hz", ranges: [], settable: true },
  { code: 13, name: "TEMP", label: "°C", unit: "°C", ranges: [], settable: true },
];

const near = (a: number, b: number) => Math.abs(a - b) <= 1e-9 * Math.max(Math.abs(a), Math.abs(b), 1e-12);

function rangeLabel(m: Mode | undefined, v: number | undefined): string {
  if (v === undefined || Number.isNaN(v)) return "?";
  if (v === 0) return "AUTO";
  if (v === -1) return "AUTO+";
  return m?.ranges.find((x) => near(x.value, v))?.label ?? String(v);
}

const num = (v: unknown): number | undefined => (typeof v === "number" ? v : undefined);

export class DmmElement extends LitElement implements Drawable {
  static properties = { channel: { type: String }, label: { type: String } };
  declare channel: string;
  declare label: string;
  declare store: Store;
  declare control: Control;

  private pending?: { what: "mode" | "range"; value: number };
  private error = "";
  private shownMode = -1; // the mode whose range buttons are drawn

  createRenderRoot() {
    return this;
  }

  render() {
    return html`<div class="title">${this.label || this.channel}</div>
      <div class="lcd">
        <div class="tags"><span class="mode"></span><span class="range"></span><span class="state"></span></div>
        <div class="reading">—</div>
        <div class="bar"><div class="fill"></div></div>
      </div>
      <div class="modes">
        ${MODES.filter((m) => m.settable).map(
          (m) =>
            html`<button class="mode-${m.code}" title=${m.name} @click=${() => this.send("mode", m.code)}>
              ${m.label}
            </button>`,
        )}
      </div>
      <div class="ranges"></div>
      <div class="detail"></div>`;
  }

  private ch(s: string): string {
    return `${this.channel}.${s}`;
  }

  private can(): boolean {
    const inst = this.channel;
    return (
      this.control.holds(inst) &&
      this.store.latest.get(`${inst}.control.armed`) === true &&
      this.store.latest.get(this.ch("func.connected")) === true &&
      this.store.latest.get(this.ch("func.screen")) === true
    );
  }

  private async send(what: "mode" | "range", value: number) {
    this.pending = { what, value };
    this.error = "";
    this.draw();
    const a = await this.control.write(this.ch(`func.${what}.set`), value);
    if (!a.ok) {
      this.pending = undefined;
      this.error = a.error ?? `HTTP ${a.status}`;
    }
    this.draw();
  }

  // ranges draws the range buttons of a mode, once each time the mode changes.
  private ranges(m: Mode | undefined) {
    const host = this.querySelector<HTMLElement>(".ranges");
    if (!host) return;
    const code = m?.code ?? 0;
    if (code === this.shownMode) return;
    this.shownMode = code;
    host.replaceChildren();
    if (!m || m.ranges.length === 0) return;
    for (const rg of [{ value: 0, label: "AUTO" }, ...m.ranges]) {
      const b = document.createElement("button");
      b.textContent = rg.label;
      b.dataset.value = String(rg.value);
      b.addEventListener("click", () => void this.send("range", rg.value));
      host.append(b);
    }
  }

  draw() {
    const q = <T extends Element>(s: string) => this.querySelector<T>(s);
    const reading = q<HTMLElement>(".reading");
    const detail = q<HTMLElement>(".detail");
    if (!reading || !detail) return;
    const latest = this.store.latest;
    const known = this.store.channels.has(this.ch("meas.display"));
    const connected = latest.get(this.ch("func.connected")) === true;
    const screen = latest.get(this.ch("func.screen")) === true;
    const modeHeld = num(latest.get(this.ch("func.mode.applied")));
    const rangeHeld = num(latest.get(this.ch("func.range.applied")));
    const modeSet = num(latest.get(this.ch("func.mode.set")));
    const rangeSet = num(latest.get(this.ch("func.range.set")));
    const m = MODES.find((x) => x.code === modeHeld);

    const over = latest.get(this.ch("meas.over")) === true;
    const text = latest.get(this.ch("meas.display"));
    reading.textContent = typeof text === "string" && text !== "" ? text : "—";
    reading.classList.toggle("over", over);
    this.classList.toggle("stale", !connected || !screen);
    q<HTMLElement>(".mode")!.textContent = m?.name ?? (modeHeld === undefined ? "" : `mode ${modeHeld}`);
    q<HTMLElement>(".range")!.textContent = m && m.ranges.length ? rangeLabel(m, rangeHeld) : "";
    q<HTMLElement>(".state")!.textContent = !known
      ? "no such multimeter yet"
      : !connected
        ? "not connected"
        : !screen
          ? "not on its multimeter screen"
          : "";

    // The analog bar: the reading against its range's full scale, as the
    // meter's own bar shows it. On AUTO the scale is the range the meter's
    // display shows it on, which the text alone says; so the bar is drawn only
    // on a fixed range, where the scale is known.
    const v = num(latest.get(this.ch("meas.value")));
    const valid = latest.get(this.ch("meas.valid")) === true;
    const full = rangeHeld !== undefined && rangeHeld > 0 ? rangeHeld : undefined;
    const frac = over ? 1 : valid && v !== undefined && full ? Math.min(1, Math.abs(v) / full) : 0;
    q<HTMLElement>(".fill")!.style.width = `${(frac * 100).toFixed(1)}%`;
    q<HTMLElement>(".bar")!.style.visibility = full || over ? "visible" : "hidden";

    this.ranges(m);
    const can = this.can();
    for (const mm of MODES) {
      const b = q<HTMLButtonElement>(`.mode-${mm.code}`);
      if (!b) continue;
      b.classList.toggle("on", mm.code === modeHeld || (mm.code === 7 && modeHeld === 8));
      b.classList.toggle("asked", this.pending?.what === "mode" && this.pending.value === mm.code);
      b.disabled = !can;
    }
    for (const b of this.querySelectorAll<HTMLButtonElement>(".ranges button")) {
      const val = Number(b.dataset.value);
      b.classList.toggle("on", rangeHeld !== undefined && (near(val, rangeHeld) || (val === 0 && rangeHeld === -1)));
      b.classList.toggle("asked", this.pending?.what === "range" && near(this.pending.value, val));
      b.disabled = !can;
    }

    // A write is pending until the set account carries it and the meter has
    // answered with a reading that names a mode and range.
    if (this.pending) {
      const set = this.pending.what === "mode" ? modeSet : rangeSet;
      if (set !== undefined && near(set, this.pending.value)) this.pending = undefined;
    }
    const modeDiffers = modeSet !== undefined && modeHeld !== undefined && modeSet !== modeHeld;
    const rangeDiffers =
      !modeDiffers && rangeSet !== undefined && rangeHeld !== undefined && !Number.isNaN(rangeHeld) && !near(rangeSet, rangeHeld);
    const err = latest.get(this.ch("func.error"));
    let d = "";
    if (this.pending) d = `sending ${this.pending.what}…`;
    else if (this.error) d = this.error;
    else if (modeDiffers) {
      const ms = MODES.find((x) => x.code === modeSet);
      d = `asked for ${ms?.name ?? modeSet}; the meter holds ${m?.name ?? modeHeld}`;
    } else if (rangeDiffers) d = `asked for ${rangeLabel(m, rangeSet)}; the meter holds ${rangeLabel(m, rangeHeld)}`;
    else if (typeof err === "string" && err) d = err;
    else if (!can && known && connected && screen) d = "take control and arm it to change the mode or range";
    detail.textContent = d;
    this.classList.toggle("unresolved", !known);
    this.classList.toggle("pending", this.pending !== undefined);
    this.classList.toggle("refused", this.error !== "");
    this.classList.toggle("differs", (modeDiffers || rangeDiffers) && this.pending === undefined);
  }
}

customElements.define("ktest-dmm", DmmElement);
