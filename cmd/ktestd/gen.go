//go:build linux

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"time"

	"github.com/trukeio/logb"

	"github.com/trukeio/ktest/gen"
	"github.com/trukeio/ktest/record"
)

// A genDriver is one signal generator as the daemon drives it: an AD9834 behind
// a Pico on USB. A goroutine owns the port, as one owns each supply.
//
// A generator is an output, so what switches it off is what §7 asks of one: a
// disarm and the stop do, and so does the daemon as it connects and as it ends.
// A daemon that dies cannot, so the generator is told to do it by itself when
// it has heard nothing for a while; the polling is what it hears.
//
// The chip cannot be read back. What is recorded as applied is what the Pico
// says it sent to the chip.
type genDriver struct {
	name string
	path string
	poll time.Duration
	hold time.Duration

	// cmds carries admitted writes; only the loop sends on it, after checking
	// there is room.
	cmds chan genCmd
	// off wakes the driver for a stop, and stopped is the latest stop's number.
	// A write admitted before a stop and not yet carried out is not carried out
	// after it, which would switch the output on again.
	off     chan struct{}
	stopped atomic.Uint32
	events  chan<- genEvent
}

func newGenDriver(sp genSpec, poll, hold time.Duration, events chan<- genEvent) *genDriver {
	return &genDriver{name: sp.name, path: sp.path, poll: poll, hold: hold,
		cmds: make(chan genCmd, 8), off: make(chan struct{}, 1), events: events}
}

// stopOutput has the driver switch the output off before anything else it has
// been given. Only the loop calls it.
func (d *genDriver) stopOutput(seq uint32) {
	d.stopped.Store(seq)
	select {
	case d.off <- struct{}{}:
	default: // the driver has yet to take the last one, and will find this number
	}
}

// A genSpec is one -gen flag: name=/dev/ttyACM0.
type genSpec struct {
	name string
	path string
}

type genFlags []genSpec

func (f *genFlags) String() string {
	var s []string
	for _, x := range *f {
		s = append(s, x.name+"="+x.path)
	}
	return strings.Join(s, " ")
}

func (f *genFlags) Set(v string) error {
	name, path, ok := strings.Cut(v, "=")
	if !ok || name == "" || path == "" {
		return errors.New(`want name=device, e.g. gen1=/dev/ttyACM0`)
	}
	if !validInstName(name) {
		return fmt.Errorf("signal generator name %q: up to 16 letters, digits, '-' or '_'", name)
	}
	for _, x := range *f {
		if x.name == name {
			return fmt.Errorf("signal generator %s is named twice", name)
		}
	}
	*f = append(*f, genSpec{name: name, path: path})
	return nil
}

// genPart is the one part of a generator, and its quantities: gen1.out.freq.set.
const genPart = "out"

var genQuantities = []string{"freq", "phase", "wave", "on", "square"}

type genCmd struct {
	what  string
	value float64
	seq   uint32
	reply chan reply
}

type genEventKind int

const (
	geConnected genEventKind = iota
	geDisconnected
	geState
)

type genEvent struct {
	d     *genDriver
	kind  genEventKind
	t     time.Time
	seq   uint32
	why   uint8 // as a supply's: evApplied, evReadback, evConnected, evOff
	state gen.State
	id    gen.Identity
	err   error
}

var (
	errGenNotConnected = errors.New("the signal generator is not connected")
	errGenBusy         = errors.New("the signal generator has too many writes waiting; try again")
	errGenInstrument   = errors.New("the signal generator stopped answering")
	errGenRefused      = errors.New("the signal generator cannot do that")
	errGenStopped      = errors.New("the signal generator was stopped before this write was carried out")
)

// connect opens the generator with its output off and its hold set.
func (d *genDriver) connect() (*gen.Generator, gen.State, error) {
	g, err := gen.Open(d.path, time.Second)
	if err != nil {
		return nil, gen.State{}, err
	}
	var st gen.State
	if err = g.SetOutput(false); err == nil {
		if v := g.Identity().Version; v != gen.Firmware {
			err = fmt.Errorf("firmware is version %s, not %s: install firmware/ad9834", v, gen.Firmware)
		} else if err = g.SetHold(d.hold); err == nil {
			st, err = g.State()
		}
	}
	if err != nil {
		g.Close()
		return nil, st, err
	}
	return g, st, nil
}

// run owns the port until stop is closed.
func (d *genDriver) run(stop <-chan struct{}) {
	var g *gen.Generator
	var last gen.State
	var retry <-chan time.Time = time.After(0)
	reported := false // a disconnection is recorded once, not at every retry
	tick := time.NewTicker(d.poll)
	defer tick.Stop()

	emit := func(e genEvent) {
		e.d, e.t = d, time.Now()
		select {
		case d.events <- e:
		case <-stop:
		}
	}
	drop := func(err error) {
		if g != nil {
			g.Close()
			g = nil
		}
		if !reported {
			emit(genEvent{kind: geDisconnected, err: err})
			reported = true
		}
		retry = time.After(2 * time.Second)
	}
	switchOff := func() {
		if g == nil {
			return // connecting switches it off
		}
		seq := d.stopped.Load()
		err := g.SetOutput(false)
		if err == nil {
			last, err = g.State()
		}
		if err != nil {
			drop(err)
			return
		}
		emit(genEvent{kind: geState, why: evOff, seq: seq, state: last})
	}
	do := func(cmd genCmd) {
		err := d.exec(g, cmd)
		var refused *gen.Refused
		if errors.As(err, &refused) {
			err = fmt.Errorf("%w: %s", errGenRefused, refused.Reason)
		}
		if err == nil || errors.Is(err, errGenRefused) {
			st, serr := g.State()
			if serr != nil {
				err = serr
			} else {
				last = st
				emit(genEvent{kind: geState, why: evApplied, seq: cmd.seq, state: st, err: err})
			}
		}
		if err != nil && !errors.Is(err, errGenRefused) && !errors.Is(err, errGenStopped) && !errors.Is(err, errGenNotConnected) {
			drop(err)
			err = fmt.Errorf("%w: %v", errGenInstrument, err)
		}
		cmd.reply <- reply{seq: cmd.seq, err: err}
	}

	for {
		// The stop before anything else that is waiting.
		select {
		case <-d.off:
			switchOff()
			continue
		default:
		}
		select {
		case <-stop:
			if g != nil {
				g.SetOutput(false)
				g.Close()
			}
			return

		case <-retry:
			retry = nil
			c, st, err := d.connect()
			if err != nil {
				drop(err)
				continue
			}
			g, last, reported = c, st, false
			emit(genEvent{kind: geConnected, id: g.Identity()})
			emit(genEvent{kind: geState, why: evConnected, state: st})

		case <-d.off:
			switchOff()

		case cmd := <-d.cmds:
			do(cmd)

		case <-tick.C:
			if g == nil {
				continue
			}
			st, err := g.State()
			if err != nil {
				drop(err)
				continue
			}
			if st != last {
				emit(genEvent{kind: geState, why: evReadback, state: st})
			}
			last = st
		}
	}
}

// exec carries out one write.
func (d *genDriver) exec(g *gen.Generator, cmd genCmd) error {
	if cmd.seq < d.stopped.Load() {
		return errGenStopped
	}
	if g == nil {
		return errGenNotConnected
	}
	var err error
	switch cmd.what {
	case "freq":
		_, err = g.SetFreq(cmd.value)
	case "phase":
		_, err = g.SetPhase(cmd.value)
	case "wave":
		err = g.SetWave(gen.Wave(cmd.value))
	case "square":
		err = g.SetSquare(cmd.value != 0)
	case "on":
		err = g.SetOutput(cmd.value != 0)
	}
	return err
}

// genInst is a signal generator as the loop records it.
type genInst struct {
	drv     *genDriver
	out     *teeStream
	set     gen.State
	known   [5]bool // whether each of genQuantities has been set since the daemon started
	applied gen.State
}

// The out record layout, in bytes: t 0–7, seq 8–11, event 12, flags 13
// (connected bit 0, freq.known bit 1, phase.known bit 2, wave.known bit 3,
// on.known bit 4, on.set bit 5, on.applied bit 6), wave.set 14, wave.applied
// 15, freq.set 16–23, phase.set 24–31, freq.applied 32–39, phase.applied 40–47,
// error 48–111, flags 112 (square.known bit 0, square.set bit 1, square.applied
// bit 2).
const (
	goSeq      = 8
	goEvent    = 12
	goFlags    = 13
	goWaveSet  = 14
	goWaveApp  = 15
	goFreqSet  = 16
	goPhaseSet = 24
	goFreqApp  = 32
	goPhaseApp = 40
	goErr      = 48
	goErrLen   = 64
	goSquare   = goErr + goErrLen
	goBytes    = goSquare + 8

	// Field indices the guards refer to; Schema puts the axis at 0.
	goFieldConn  = 3
	goFieldKnown = 4 // of freq; phase, wave, on and square follow
)

// genSchema is a generator's settings, <gen>.out, with what a client asked for
// beside what the generator reports.
func genSchema(name string) *logb.Schema {
	const waves = "1 sine, 2 triangle"
	return record.Schema(name+"."+genPart, 8*goBytes, []logb.Field{
		u32("seq", goSeq, "the request this record answers; 0 for what the generator reported unasked"),
		u8("event", goEvent, "1 a write was admitted, 2 the generator's report after it, 3 a poll found a change, "+
			"4 the generator answered, 5 it stopped answering, 6 a stop, a disarm or the daemon's end switched the output off"),
		held(bit("connected", goFlags, 0, "the generator is answering")),
		held(bit("freq.known", goFlags, 1, "freq.set has been set since the daemon started")),
		held(bit("phase.known", goFlags, 2, "phase.set has been set since the daemon started")),
		held(bit("wave.known", goFlags, 3, "wave.set has been set since the daemon started")),
		held(bit("on.known", goFlags, 4, "on.set has been set since the daemon started")),
		held(bit("square.known", goSquare, 0, "square.set has been set since the daemon started")),
		guard(held(f64("freq.set", goFreqSet, "Hz", "the frequency a client asked for")), goFieldKnown),
		guard(held(f64("phase.set", goPhaseSet, "deg", "the phase a client asked for")), goFieldKnown+1),
		guard(held(u8("wave.set", goWaveSet, "the waveform a client asked for: "+waves)), goFieldKnown+2),
		guard(held(bit("on.set", goFlags, 5, "the output state a client asked for")), goFieldKnown+3),
		guard(held(bit("square.set", goSquare, 1, "whether a client asked for the square output as well, which is there while the output is on")), goFieldKnown+4),
		guard(held(f64("freq.applied", goFreqApp, "Hz", "the frequency sent to the chip, rounded to its steps")), goFieldConn),
		guard(held(f64("phase.applied", goPhaseApp, "deg", "the phase sent to the chip, rounded to its steps")), goFieldConn),
		guard(held(u8("wave.applied", goWaveApp, "the waveform sent to the chip: "+waves)), goFieldConn),
		guard(held(bit("on.applied", goFlags, 6, "the output state sent to the chip")), goFieldConn),
		guard(held(bit("square.applied", goSquare, 2, "whether the square output is selected; it is there while on.applied")), goFieldConn),
		str("error", goErr, goErrLen, "what the generator refused, or why it stopped answering; empty for none"),
	}, map[string]string{
		"instrument": name,
		"source": "the ktestd signal generator driver: requests as admitted, then what the generator's controller says " +
			"it sent to the AD9834, which cannot be read back; neither is a measurement of the output",
		"clock": "userspace: the daemon's clock when it asked or was answered",
	})
}

// genCheck refuses, before it is numbered, a waveform there is not. The rest is
// the generator's to refuse.
func genCheck(r *request) error {
	if r.what == "wave" && r.value != float64(gen.Sine) && r.value != float64(gen.Triangle) {
		return fmt.Errorf("%w: a waveform is %d, sine, or %d, triangle", errGenRefused, gen.Sine, gen.Triangle)
	}
	return nil
}

// genSet records an admitted write and hands it to the generator.
func (l *loop) genSet(in *inst, r *request, t time.Time) reply {
	g := in.gen
	switch r.what {
	case "freq":
		g.set.Freq, g.known[0] = r.value, true
	case "phase":
		g.set.Phase, g.known[1] = r.value, true
	case "wave":
		g.set.Wave, g.known[2] = gen.Wave(r.value), true
	case "on":
		g.set.On, g.known[3] = r.value != 0, true
	case "square":
		g.set.Square, g.known[4] = r.value != 0, true
	}
	l.genOut(in, t, l.seq, evRequested, "")
	g.drv.cmds <- genCmd{what: r.what, value: r.value, seq: l.seq, reply: r.reply}
	return reply{deferred: true}
}

// genEvent records what a generator reported.
func (l *loop) genEvent(e genEvent) {
	in := l.insts[e.d.name]
	switch e.kind {
	case geConnected:
		in.connected = true
		for k, v := range map[string]string{"mclk": limitString(&e.id.MCLK), "firmware": e.id.Version} {
			if err := l.w.Meta("gen."+in.name+"."+k, v); err != nil {
				fatalf("write: %v", err)
			}
		}
	case geDisconnected:
		in.connected = false
		msg := "not answering"
		if e.err != nil {
			msg = e.err.Error()
		}
		l.genOut(in, e.t, 0, evDisconnected, msg)
	case geState:
		in.gen.applied = e.state
		msg := ""
		if e.err != nil {
			msg = e.err.Error()
		}
		l.genOut(in, e.t, e.seq, e.why, msg)
	}
}

// genShutdown switches every generator's output off as the daemon ends, and
// waits a moment for each to say so, so that the recording has it.
func (l *loop) genShutdown() {
	waiting := map[string]bool{}
	for name, in := range l.insts {
		if in.gen != nil && in.connected {
			l.seq++
			waiting[name] = true
			in.gen.drv.stopOutput(l.seq)
		}
	}
	late := time.After(2 * time.Second)
	for len(waiting) > 0 {
		select {
		case e := <-l.gens:
			l.genEvent(e)
			if e.kind == geDisconnected || e.why == evOff && e.seq == e.d.stopped.Load() {
				delete(waiting, e.d.name)
			}
		case <-late:
			return
		}
	}
}

func (l *loop) genOut(in *inst, t time.Time, seq uint32, why uint8, msg string) {
	g := in.gen
	err := l.w.Write(t, g.out, func(rec []byte) {
		le := binary.LittleEndian
		le.PutUint32(rec[goSeq:], seq)
		rec[goEvent] = why
		var fl byte
		for b, on := range []bool{in.connected, g.known[0], g.known[1], g.known[2], g.known[3], g.set.On, g.applied.On} {
			if on {
				fl |= 1 << b
			}
		}
		rec[goFlags] = fl
		fl = 0
		for b, on := range []bool{g.known[4], g.set.Square, g.applied.Square} {
			if on {
				fl |= 1 << b
			}
		}
		rec[goSquare] = fl
		rec[goWaveSet], rec[goWaveApp] = byte(g.set.Wave), byte(g.applied.Wave)
		le.PutUint64(rec[goFreqSet:], math.Float64bits(g.set.Freq))
		le.PutUint64(rec[goPhaseSet:], math.Float64bits(g.set.Phase))
		le.PutUint64(rec[goFreqApp:], math.Float64bits(g.applied.Freq))
		le.PutUint64(rec[goPhaseApp:], math.Float64bits(g.applied.Phase))
		copy(rec[goErr:goErr+goErrLen], truncate(msg, goErrLen))
	})
	if err != nil {
		fatalf("write: %v", err)
	}
}
