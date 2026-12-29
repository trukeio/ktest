# Truke Ktest

Ktest turns a Linux machine and the test equipment connected to it into an
instrument rack you use from a browser. It covers three jobs that are usually
done by three unrelated tools:

- **Bus work.** CAN and CAN FD monitoring, decoding, transmit and replay over
  SocketCAN. LIN, ISO-TP and J1939 are planned.
- **Bench work.** Programmable supplies and oscilloscopes over SCPI, and the
  FNIRSI TMP-610S multimeter, Cypress FX2 logic analyzer boards and an AD9834
  signal generator (through a Raspberry Pi Pico 2) over USB.
  Loads and other signal generators are planned.
- **Recording.** Everything above goes onto one timeline, in one open format,
  [Logb](https://github.com/trukeio/logb).

Having all three in one place is the reason the project exists. Bus tools do not
see the bench, and bench software does not see the bus, so today a supply
transient and the CAN traffic it caused have to be matched up by hand.

Ktest is meant as an open alternative to proprietary test environments such as
Vector CANoe. It is MIT licensed, and it keeps your test data in an open format.

<p>
  <a href="doc/ktest1.png"><img src="doc/ktest1.png" width="49%" alt="The rack driving a bench supply: gauges, setpoints and a live voltage and current plot"></a>
  <a href="doc/ktest2.png"><img src="doc/ktest2.png" width="49%" alt="The rack driving a supply and an oscilloscope: supply controls and a 1 kHz sine on the scope"></a>
</p>

The rack has two styles, plain and drawn as an actual instrument rack. Choose one under
**Edit panel → Style**, or put `"style": "rack"` in the panel file.

<p>
  <a href="doc/ktest3.png"><img src="doc/ktest3.png" width="80%" alt="The instrument rack style: a bench supply as a metal unit between two rails, with screens, keys and knobs"></a>
</p>

## How it works

```
  browser (any OS)
      |  REST (control)     HTTP chunked response (Logb stream)
      v                                  ^
  +---------------------------------------------------+
  |  ktestd (Go, Linux)                               |
  |  bus layer      instrument layer   ->  .logb file |
  +---------------------------------------------------+
      |                    |
   CAN interfaces     bench instruments
```

- **The daemon owns the hardware.** It keeps connections open and leases
  sessions, and a run continues if the browser disconnects.
- **Everything produced is a Logb stream.** The file on disk and the bytes on
  the wire use the same format, so the live view and replay share one decoder.
- **Control goes one way.** Commands go in over REST, and results come back only
  on the stream. Nothing is actuated by default: a client must take a lease and
  arm the rack first, and every action is checked against limits that are
  written into the recording.
- **Timing is handled below the daemon.** The kernel runs cyclic transmit
  (CAN_BCM), not the daemon's event loop.

The full design is in [doc/test-software-outline.md](doc/test-software-outline.md).

## Commands

| Command | What it does |
| --- | --- |
| `cmd/ktestd` | The rack daemon. Records a bus, drives supplies and scopes, and serves the browser UI over HTTPS. |
| `cmd/canlogb` | A small CAN recorder: SocketCAN in, Logb out. It has no control plane, so it cannot actuate anything. |
| `cmd/monitor-check` | Replays a recording through a DUT contract's monitors, offline, and prints every transition; `-expect` turns it into a check, and `-live` holds a DUT rack's own live transitions to the replay. |
| `peer` | The lab rack's driver for a DUT rack: its contract, its lease, its monitors' stream and its clock. |
| `cmd/sublat` | Measures how late a DUT rack's monitor transitions reach a `/stream/sub` subscriber. |
| `cmd/logbcheck` | Checks a recording against independent references, such as candump logs and simulator transcripts. It also checks every control decision against the declared limits. |
| `cmd/psusim` | A simulated two-channel bench supply (Keysight SCPI dialect) with a resistive load on each channel. |
| `cmd/gensim` | A simulated AD9834 signal generator on a pty, speaking the protocol of `firmware/ad9834`. |
| `cmd/dmmsim` | A simulated FNIRSI TMP-610S multimeter on a pty, speaking its USB serial protocol, firmware quirks included. |
| `cmd/lacap` | Captures 8 or 16 digital inputs with a Cypress FX2 (CY7C68013A) logic analyzer board, or a simulated one, and writes a VCD. `-decode` reads UART, LIN and CAN (classic and FD) from them. The board needs sigrok's firmware, from the `sigrok-firmware-fx2lafw` package. `ktestd -la` runs the same board in the rack. |
| `cmd/scopesim` | A simulated oscilloscope (Siglent SDS1000X-E SCPI dialect). |
| `cmd/dutsim` | A simulated DUT on a CAN interface. It sends an alive counter and an engine speed, reads its supply from `psusim`, and reacts to a dip in one of four configured ways. Its frames are in `dut/dutsim.dbc`. |
| `cmd/vcanprobe` | Measures what a SocketCAN interface can actually do (timestamping, pacing, overflow). |

The Go packages are `can/` (SocketCAN), `record/` (frames to Logb), `stream/`
(fanning out a Logb stream to many consumers), `psu/`, `scope/`, `dmm/`, `gen/` and `la/`
(instrument drivers and simulators), and `access/` and `panel/` (see below). The
browser UI is in `web/`. It is written in TypeScript, and its built output in
`web/dist/` is committed and embedded in `ktestd`.

### Building another rack on ktest

`ktestd` is not the only program that serves this rack. [krackd](https://github.com/trukeio/rack),
a rack of Docker services, uses the same access control, panel format and browser UI. It does so
through two packages and the UI's sources:

- **`access/`** handles who may do what over HTTPS:
  - Named tokens with a `view` or `operate` role, read from a tokens file. The file holds one
    `name role sha256` line per token, made with `PrintNewToken`.
  - The `Authenticated` middleware, which puts the caller (`CallerOf`) on each request.
  - `Local`, for a listener that needs no token.
  - JSON errors in the form `{"error", "seq"}`.
  - The TLS certificate (`LoadOrMakeCert`): the operator's own, or a self-signed one kept in the
    program's state directory, with its sha256 and pin for the log.
- **`panel/`** checks a rack's panel JSON (`Check`) and writes it atomically (`ReplaceFile`):
  - Groups, widgets and their placement.
  - Faceplate groups (`style: "faceplate"`, with an icon, subtitle, status channel and info lines).
  - Every widget type the UI draws.

  What a program allows a widget to set is given as `Rules`. ktestd's rules name its
  instruments' settable channels and waveforms. The zero `Rules` makes a read-only panel, which
  is what krackd uses.
- **`web/src`** is used from source by another program's own Vite build, through an alias. It
  provides the store, stream worker, rack (`rack.ts`) and editor. `Rack` takes a row height and a
  `decorate` hook for adding a program's own controls to a box. `services.ts` has the widgets
  for services: `tile` (a value and its sparkline), `bar`, `ring` and `lamps`, and the faceplate
  header.

## Getting started

The [user manual](https://trukeio.github.io/ktest/) ([source](doc/manual.html)) covers building and installing, setting up a
bench, the rack, scripting, limits and access in full. What follows is the
short version.

You need Linux and Go 1.25 or newer. The CAN and recording code uses AF_CAN
directly, so it only builds on Linux.

`go.mod` uses a `replace` directive that expects Logb to be checked out next to
this repository:

```sh
git clone https://github.com/trukeio/logb ../logb
go build ./...
go test ./...
```

Without hardware, use a virtual CAN interface:

```sh
sudo modprobe vcan
sudo ip link add dev vcan0 type vcan
sudo ip link set up vcan0
```

Then run one of the demos. Each demo uses a simulated instrument, so no
hardware is needed:

- [examples/supply-bench](examples/supply-bench/README.md) drives a simulated
  bench supply at `https://localhost:8443/`.
- [examples/scope-bench](examples/scope-bench/README.md) drives a simulated
  oscilloscope at `https://localhost:8444/`.
- [examples/gen-bench](examples/gen-bench/README.md) drives an AD9834 signal
  generator through a Raspberry Pi Pico 2, or a simulated one, at
  `https://localhost:8447/`.
- [examples/gen-scope-bench](examples/gen-scope-bench/README.md) has that
  generator and an oscilloscope on its outputs in one rack, each real or
  simulated, at `https://localhost:8448/`.
- [examples/dmm-bench](examples/dmm-bench/README.md) drives a FNIRSI TMP-610S
  multimeter on USB, or a simulated one, at `https://localhost:8445/`.
- [examples/la-bench](examples/la-bench/README.md) drives a Cypress FX2 logic
  analyzer board on USB, or a simulated one, at `https://localhost:8446/`.
- [examples/two-racks](examples/two-racks/README.md) runs a lab rack and a DUT
  rack against a simulated DUT: the DUT rack's monitors live, and the lab rack
  removing the stress when it loses them or the DUT asks.
- [examples/library-rack](examples/library-rack/README.md) is a DUT rack that is
  not ktestd: a program of its own on package `secondary`, driven by the same
  lab rack (doc/peer-protocol.md).
- [examples/two-duts](examples/two-duts/README.md) has one lab rack drive two DUT
  racks, a ktestd one and a library-rack, with two DUTs on one supply.

```sh
examples/supply-bench/demo.sh
```

The demo prints a login token. Open the URL, accept the self-signed certificate
and paste the token.

For real hardware, [examples/orangepi-zero2-mcp2518fd](examples/orangepi-zero2-mcp2518fd/README.md)
describes a CAN FD interface on an Orange Pi Zero 2.

## Rebuilding the web UI

You only need to do this if you change `web/src/`:

```sh
cd web
npm install
npm run build
npm test
```

## Status

This is early, active work. Milestones 1 to 3 of the design outline are built.
Interfaces, file layouts and flags may still change.

## License

MIT, see [LICENSE](LICENSE).
