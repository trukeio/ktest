//go:build linux

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/trukeio/logb"

	"github.com/trukeio/ktest/la"
	ladecode "github.com/trukeio/ktest/la/decode"
	"github.com/trukeio/ktest/record"
)

// A laDriver is one logic analyzer as the daemon drives it: a goroutine that
// owns the board, and while there is a capture another that reads it, so that
// a write is taken while one runs or waits for its trigger.
//
// Unlike a scope, which free-runs as it does on a bench, an analyzer captures
// when asked. Like a scope it is an input: arming gates its settings, of which
// run is one, and disarming leaves a capture going.
type laDriver struct {
	name     string
	spec     laSpec
	firmware string
	runBase  uint32

	// cmds carries admitted writes; only the loop sends on it, after checking
	// there is room.
	cmds   chan laCmd
	events chan<- laEvent
}

// laRunBase is where the i-th analyzer's run ids start. A scope numbers its
// runs from 1, and a run id is the recording's, not the stream's, so the
// analyzers count in ranges of their own.
func laRunBase(i int) uint32 { return 1<<31 | uint32(i)<<24 }

const laRunMask = 1<<24 - 1

// laMaxChanges bounds a capture in memory, at 8 bytes a change, and so in the
// recording, at 10 before compression.
const laMaxChanges = 8 << 20

// laChunk is how many changes go to the loop at once: few enough that writing
// them does not hold up the bus the loop records.
const laChunk = 16 << 10

// A laSpec is one -la flag.
type laSpec struct {
	name string
	port string      // the board's USB port; empty for the only one
	sim  string      // the signals, for a simulator
	sigs []la.Signal // the same, parsed
	wide bool
	init laSettings
	// names are what the inputs are wired to, from channel 0, for a reader of
	// the recording. The channels stay d0, d1, ...: §4's names do not move.
	names []string
	// decoders are what is read from every capture.
	decoders []ladecode.Decoder
}

func (s laSpec) channels() int { return la.Config{Wide: s.wide}.Channels() }

func (s laSpec) source() string {
	switch {
	case s.sigs != nil:
		return "sim:" + s.sim
	case s.port != "":
		return "usb:" + s.port
	}
	return "usb"
}

type laFlags []laSpec

func (f *laFlags) String() string {
	var s []string
	for _, x := range *f {
		s = append(s, x.name+"="+x.source())
	}
	return strings.Join(s, " ")
}

func (f *laFlags) Set(v string) error {
	name, rest, ok := strings.Cut(v, "=")
	if !ok || name == "" || rest == "" {
		return errors.New(`want name=usb or name=sim:signal+signal, e.g. la1=usb,rate=24M`)
	}
	if err := instrumentName("logic analyzer", name); err != nil {
		return err
	}
	for _, x := range *f {
		if x.name == name {
			return fmt.Errorf("logic analyzer %s is named twice", name)
		}
	}
	sp := laSpec{name: name, init: laSettings{rate: 1_000_000, length: 100 * time.Millisecond}}
	parts := strings.Split(rest, ",")
	switch kind, arg, _ := strings.Cut(parts[0], ":"); kind {
	case "usb":
		sp.port = arg
	case "sim":
		sp.sim = arg
		for _, one := range strings.Split(arg, "+") {
			sig, err := la.ParseSignal(one)
			if err != nil {
				return err
			}
			sp.sigs = append(sp.sigs, sig)
		}
	default:
		return fmt.Errorf("logic analyzer %s: %q: want usb, usb:port or sim:signals", name, parts[0])
	}
	decoders := ""
	for _, p := range parts[1:] {
		key, val, _ := strings.Cut(p, "=")
		var err error
		switch key {
		case "wide":
			if val != "" {
				err = errors.New("it takes no value")
			}
			sp.wide = true
		case "rate":
			sp.init.rate, err = la.ParseRate(val)
		case "pre":
			sp.init.pre, err = time.ParseDuration(val)
		case "length":
			sp.init.length, err = time.ParseDuration(val)
		case "names":
			sp.names = strings.Split(val, "+")
		case "decode":
			decoders = val
			if val == "" {
				err = errors.New("it names no decoder")
			}
		default:
			err = errors.New("no such option")
		}
		if err != nil {
			return fmt.Errorf("logic analyzer %s: %s: %w", name, p, err)
		}
	}
	if err := sp.init.check(sp.wide); err != nil {
		return fmt.Errorf("logic analyzer %s: %w", name, err)
	}
	if n := max(len(sp.names), len(sp.sigs)); n > sp.channels() {
		return fmt.Errorf("logic analyzer %s: %d inputs named, and it has %d", name, n, sp.channels())
	}
	if decoders != "" { // last, since wide may come after it
		var err error
		if sp.decoders, err = parseDecoders(decoders, sp.channels()); err != nil {
			return fmt.Errorf("logic analyzer %s: %s", name, strings.TrimPrefix(err.Error(), "decode: "))
		}
	}
	*f = append(*f, sp)
	return nil
}

// A channel's part in the trigger, as la<N>.trigger.d<N> numbers it.
const (
	ltNone = iota
	ltLow
	ltHigh
	ltRise
	ltFall
	ltEither
)

const laTrigDesc = "0 none, 1 low, 2 high, 3 rises, 4 falls, 5 either edge"

// What run may be set to.
const (
	runStop   = 0
	runOnce   = 1
	runRepeat = 2
)

// What the analyzer is doing.
const (
	laIdle      = 0
	laWaiting   = 1 // sampling, its trigger not met yet
	laCapturing = 2
)

const (
	laMaxLength = time.Hour
	laMaxPre    = 10 * time.Minute
)

// laSettings is how a capture is taken.
type laSettings struct {
	rate   uint64
	pre    time.Duration
	length time.Duration
	trig   [16]uint8
}

func (s laSettings) check(wide bool) error {
	if err := (la.Config{Rate: s.rate, Wide: wide}).Check(); err != nil {
		return errors.New(strings.TrimPrefix(err.Error(), "la: "))
	}
	if s.pre < 0 || s.pre > laMaxPre {
		return fmt.Errorf("the time kept from before the trigger is 0 to %v, not %v", laMaxPre, s.pre)
	}
	if s.length <= 0 || s.length > laMaxLength {
		return fmt.Errorf("the length of a capture is more than 0 and up to %v, not %v", laMaxLength, s.length)
	}
	return nil
}

// trigger is the settings' condition, or nil if no channel has a part in it.
func (s laSettings) trigger() *la.Trigger {
	t := &la.Trigger{}
	for ch, c := range s.trig {
		b := uint16(1) << ch
		switch c {
		case ltLow:
			t.Mask |= b
		case ltHigh:
			t.Mask |= b
			t.Level |= b
		case ltRise:
			t.Rise |= b
		case ltFall:
			t.Fall |= b
		case ltEither:
			t.Either |= b
		}
	}
	if *t == (la.Trigger{}) {
		return nil
	}
	return t
}

func (s laSettings) options(wide bool) la.Options {
	cfg := la.Config{Rate: s.rate, Wide: wide}
	return la.Options{Config: cfg, Trigger: s.trigger(), Pre: cfg.Samples(s.pre),
		Samples: max(1, cfg.Samples(s.length)), MaxChanges: laMaxChanges}
}

// with is the settings after one write. The value has been through laCheck.
func (s laSettings) with(part, what string, v float64) laSettings {
	switch {
	case part == "trigger":
		s.trig[laInput(what)] = uint8(v)
	case what == "rate":
		s.rate = uint64(v)
	case what == "pre":
		s.pre = seconds(v)
	case what == "length":
		s.length = seconds(v)
	}
	return s
}

// seconds is a number of them as a duration; one too long to be a duration is
// the longest there is.
func seconds(v float64) time.Duration {
	if v >= math.MaxInt64/1e9 {
		return math.MaxInt64
	}
	return time.Duration(math.Round(v * 1e9))
}

var laQuantities = []string{"rate", "pre", "length", "run"}

// laInput is the channel d<N> names, or -1.
func laInput(what string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(what, "d"))
	if err != nil || what != "d"+strconv.Itoa(n) || n < 0 || n > 15 {
		return -1
	}
	return n
}

// laHasQuantity says whether an analyzer of so many channels has a setting.
func laHasQuantity(part, what string, channels int) bool {
	switch part {
	case "capture":
		for _, q := range laQuantities {
			if q == what {
				return true
			}
		}
	case "trigger":
		ch := laInput(what)
		return ch >= 0 && ch < channels
	}
	return false
}

type laCmd struct {
	part, what string
	value      float64
	seq        uint32
	reply      chan reply
}

type laEventKind int

const (
	leConnected laEventKind = iota
	leDisconnected
	leState // the settings in force and what the analyzer is doing
	leBegin // a capture follows: its run
	leChunk // some of its changes, or of what a decoder made of them
	leEnd   // and its account; a capture that kept nothing has only this
)

type laEvent struct {
	d    *laDriver
	kind laEventKind
	t    time.Time
	seq  uint32
	why  uint8

	applied laSettings
	run     uint8 // as set: once, repeat or stop
	state   uint8

	runID  uint32
	params map[string]string
	base   time.Time
	recs   []byte
	dec    int // with leChunk: whose they are, a decoder from 1 on or 0 for the changes
	acq    laAcq
	view   []byte // with leEnd: the rack's picture
	notes  []byte // and what is written on it

	idn string
	err error
}

// laAcq is what <la>.acq says of a capture.
type laAcq struct {
	event       uint8
	end         la.End
	triggered   bool
	haveDrift   bool
	changes     uint32
	decoded     uint32
	samples     uint64
	rate        float64
	first, last time.Duration // from the record's time
	uncertainty time.Duration
	drift       float64
	dropped     bool // the rack did not get its picture
	msg         string
}

// What an acquisition record says happened.
const (
	lqRecorded = 1 // the capture is in this recording
	lqBlind    = 2 // the wait for the trigger was cut short, and what came then was not seen
	lqFailed   = 3 // the capture kept nothing
)

var (
	errLaNotConnected = errors.New("the logic analyzer is not connected")
	errLaBusy         = errors.New("the logic analyzer has too many writes waiting; try again")
	errLaInstrument   = errors.New("the logic analyzer stopped answering")
	errLaRefused      = errors.New("the logic analyzer cannot do that")
)

// laDevice is a board, or what stands in for one.
type laDevice interface {
	la.Source
	Alive() error
	Close() error
}

type laSim struct{ *la.Sim }

func (laSim) Alive() error { return nil }
func (laSim) Close() error { return nil }

func (d *laDriver) open() (laDevice, string, error) {
	if d.spec.sigs != nil {
		return laSim{&la.Sim{Signals: d.spec.sigs}}, "ktest simulated logic analyzer, " + d.spec.sim, nil
	}
	b, err := la.Open(d.spec.port, d.firmware)
	if err != nil {
		return nil, "", err
	}
	return b, fmt.Sprintf("Cypress FX2 at USB port %s, fx2lafw %s", b.Port, b.Firmware), nil
}

// laRunning is a capture under way.
type laRunning struct {
	stop      chan struct{}
	triggered chan struct{}
	done      chan laResult
}

type laResult struct {
	c   *la.Capture
	err error
}

func startCapture(dev laDevice, o la.Options) *laRunning {
	r := &laRunning{stop: make(chan struct{}), triggered: make(chan struct{}, 1), done: make(chan laResult, 1)}
	o.OnTrigger = func() { r.triggered <- struct{}{} }
	go func() {
		c, err := la.Run(dev, o, r.stop)
		r.done <- laResult{c, err}
	}()
	return r
}

// run owns the board until stop is closed.
func (d *laDriver) run(stop <-chan struct{}) {
	var dev laDevice
	var cur *laRunning
	var triggered <-chan struct{} // cur's, nil when there is nothing to hear
	var done <-chan laResult
	want, applied := d.spec.init, d.spec.init
	mode, state := uint8(runStop), uint8(laIdle)
	var runs uint32
	var retry <-chan time.Time = time.After(0)
	reported := false
	alive := time.NewTicker(2 * time.Second)
	defer alive.Stop()

	emit := func(e laEvent) bool {
		e.d = d
		if e.t.IsZero() {
			e.t = time.Now()
		}
		select {
		case d.events <- e:
			return true
		case <-stop:
			return false
		}
	}
	say := func(why uint8, seq uint32) {
		emit(laEvent{kind: leState, why: why, seq: seq, applied: applied, run: mode, state: state})
	}
	start := func() {
		applied = want
		o := applied.options(d.spec.wide)
		cur = startCapture(dev, o)
		triggered, done = cur.triggered, cur.done
		state = laCapturing
		if o.Trigger != nil {
			state = laWaiting
		}
	}
	// end takes the capture back, and is what it had by then.
	end := func() laResult {
		close(cur.stop)
		r := <-cur.done
		cur, triggered, done, state = nil, nil, nil, laIdle
		return r
	}
	drop := func(err error) {
		if dev != nil {
			dev.Close()
			dev = nil
		}
		// A capture asked for is not taken up again by a board that comes back:
		// nobody is known to be waiting for it any more.
		mode, state = runStop, laIdle
		if !reported {
			emit(laEvent{kind: leDisconnected, err: err})
			reported = true
		}
		retry = time.After(2 * time.Second)
	}
	// unmet says whether a capture ended with its trigger still awaited.
	unmet := func(c *la.Capture) bool { return !c.Triggered && applied.trigger() != nil }
	// keep hands a capture that ended by itself, or was stopped, to the loop.
	keep := func(c *la.Capture) {
		if unmet(c) {
			if c.End != la.Stopped {
				ev, msg := uint8(lqBlind), "the host did not keep up while the trigger was awaited"
				if c.End == la.Full {
					ev, msg = lqFailed, "more changes before the trigger than can be kept: ask for less pre"
				}
				emit(laEvent{kind: leEnd, acq: laAcq{event: ev, end: c.End, msg: msg, rate: float64(c.Rate)}})
			}
			return
		}
		runs++
		d.deliver(c, d.runBase|runs&laRunMask, emit)
	}
	do := func(cmd laCmd) error {
		if dev == nil {
			return errLaNotConnected
		}
		if cmd.part == "capture" && cmd.what == "run" {
			mode = uint8(cmd.value)
			switch {
			case mode == runStop && cur != nil:
				r := end()
				if r.err != nil {
					return r.err
				}
				keep(r.c)
				applied = want
			case mode != runStop && cur == nil:
				start()
			}
			say(evApplied, cmd.seq)
			return nil
		}
		want = want.with(cmd.part, cmd.what, cmd.value)
		// A capture being taken is finished as it was begun, and the next has
		// the new setting. One still waiting for a trigger waits anew for it,
		// or it might never end.
		switch state {
		case laIdle:
			applied = want
		case laWaiting:
			r := end()
			if r.err != nil {
				return r.err
			}
			if r.c.Triggered {
				// It was met just now, before the setting took effect.
				keep(r.c)
			}
			if mode == runOnce && r.c.Triggered {
				mode, applied = runStop, want
			} else {
				start()
			}
		}
		say(evApplied, cmd.seq)
		return nil
	}

	for {
		select {
		case <-stop:
			if cur != nil {
				end()
			}
			if dev != nil {
				dev.Close()
			}
			return

		case <-retry:
			retry = nil
			b, idn, err := d.open()
			if err != nil {
				drop(err)
				continue
			}
			dev, reported, applied = b, false, want
			emit(laEvent{kind: leConnected, idn: idn})
			say(evConnected, 0)

		case cmd := <-d.cmds:
			err := do(cmd)
			if err != nil && !errors.Is(err, errLaNotConnected) {
				drop(err)
				err = fmt.Errorf("%w: %v", errLaInstrument, err)
			}
			if cmd.reply != nil {
				cmd.reply <- reply{seq: cmd.seq, err: err}
			}

		case <-triggered:
			triggered = nil
			state = laCapturing
			say(evReadback, 0)

		case r := <-done:
			cur, triggered, done, state = nil, nil, nil, laIdle
			if r.err != nil {
				emit(laEvent{kind: leEnd, acq: laAcq{event: lqFailed, msg: strings.TrimPrefix(r.err.Error(), "la: "), rate: float64(applied.rate)}})
				drop(r.err)
				continue
			}
			keep(r.c)
			// Once is a capture with something in it: a wait cut short is taken
			// up again. One that could not be kept would only fail again.
			blind := unmet(r.c) && r.c.End == la.Overrun
			failed := unmet(r.c) && r.c.End == la.Full
			if mode == runRepeat && !failed || blind {
				start()
			} else {
				mode, applied = runStop, want
			}
			say(evReadback, 0)

		case <-alive.C:
			if dev == nil || cur != nil {
				continue
			}
			if err := dev.Alive(); err != nil {
				drop(err)
			}
		}
	}
}

// laTimes places a capture's samples on this computer's clock.
//
// The board says nothing about time, so sample 0 is placed at the latest it can
// have been, which is the better of the two bounds: it is the least delay seen
// in a second of reads, where the other includes the board getting going. A
// capture long enough to measure the board's clock against this one is placed
// by the rate measured rather than the nominal.
type laTimes struct {
	zero time.Time
	rate float64 // samples a second of this computer's clock
}

func timesOf(c *la.Capture) laTimes {
	t := laTimes{zero: c.Latest, rate: float64(c.Rate)}
	if c.HaveDrift {
		t.rate *= 1 + c.Drift/1e6
	}
	return t
}

func (t laTimes) at(i uint64) time.Time {
	s := float64(i) / t.rate
	whole := math.Floor(s)
	return t.zero.Add(time.Duration(whole)*time.Second + time.Duration(math.Round((s-whole)*1e9)))
}

// deliver hands a capture to the loop: its run, its changes some at a time, and
// its account last, so that an account in the recording means a whole capture.
func (d *laDriver) deliver(c *la.Capture, runID uint32, emit func(laEvent) bool) {
	ts := timesOf(c)
	base := ts.at(c.First)
	ref := base
	if c.Triggered {
		ref = ts.at(c.Trigger)
	}
	a := laAcq{event: lqRecorded, end: c.End, triggered: c.Triggered, haveDrift: c.HaveDrift, drift: c.Drift,
		changes: uint32(len(c.Changes)), samples: c.Len(), rate: float64(c.Rate),
		first: base.Sub(ref), last: ts.at(c.Last).Sub(ref), uncertainty: c.Latest.Sub(c.Earliest)}
	params := map[string]string{
		"instrument": d.name,
		"rate":       strconv.FormatUint(c.Rate, 10),
		"channels":   strconv.Itoa(c.Channels()),
		"samples":    strconv.FormatUint(c.Len(), 10),
		"end":        c.End.String(),
		"triggered":  strconv.FormatBool(c.Triggered),
		"changes":    strconv.Itoa(len(c.Changes)),
		// In seconds, from the trigger if there is one.
		"first":       g(a.first.Seconds()),
		"last":        g(a.last.Seconds()),
		"uncertainty": g(a.uncertainty.Seconds()),
		"names":       strings.Join(d.spec.names, " "),
	}
	if c.HaveDrift {
		params["drift_ppm"] = g(math.Round(c.Drift*10) / 10)
	}
	dec := laDecode(c, ts, d.spec.decoders)
	dec.params(params)
	a.decoded = dec.total
	if !emit(laEvent{kind: leBegin, t: ref, runID: runID, params: params}) {
		return
	}
	recs := make([]byte, 0, min(laChunk, len(c.Changes)+1)*llBytes)
	add := func(i uint64, v uint16) {
		n := len(recs)
		recs = recs[:n+llBytes]
		record.PutTime(recs[n:], ts.at(i).Sub(base))
		binary.LittleEndian.PutUint16(recs[n+llBits:], v)
	}
	add(c.First, c.Init)
	for k, x := range c.Changes {
		if len(recs) == cap(recs) {
			if !emit(laEvent{kind: leChunk, runID: runID, base: base, recs: recs}) {
				return
			}
			recs = make([]byte, 0, min(laChunk, len(c.Changes)-k)*llBytes)
		}
		add(x.At(), x.Bits())
	}
	if !emit(laEvent{kind: leChunk, runID: runID, base: base, recs: recs}) {
		return
	}
	for k, recs := range dec.recs {
		size := laChunk * laDecodedBytes(d.spec.decoders[k].Protocol)
		for len(recs) > 0 {
			n := min(size, len(recs))
			if !emit(laEvent{kind: leChunk, runID: runID, base: base, recs: recs[:n], dec: k + 1}) {
				return
			}
			recs = recs[n:]
		}
	}
	emit(laEvent{kind: leEnd, t: ref, base: base, runID: runID, params: params, acq: a,
		view: laViewOf(c, ts, laViewMax), notes: dec.notes})
}

// laInst is a logic analyzer as the loop records it.
type laInst struct {
	drv                   *laDriver
	capture, trigger, acq *teeStream
	logic                 *record.Batch
	viewStream, notes     *record.Batch
	decoded               []*record.Batch // by decoder
	view                  *laView         // the last capture's, nil before the first

	set      laSettings
	setRun   uint8
	known    [4]bool // as laQuantities orders them
	knownTrg uint16  // by channel
	applied  laSettings
	run      uint8
	state    uint8
	index    uint32
}

func newLaInst(w *tee, d *laDriver) (*inst, error) {
	li := &laInst{drv: d, applied: d.spec.init}
	n := d.spec.channels()
	var err error
	if li.capture, err = w.NewStream(func() *logb.Schema { return laCaptureSchema(d.name) }); err != nil {
		return nil, err
	}
	if li.trigger, err = w.NewStream(func() *logb.Schema { return laTriggerSchema(d.name, n) }); err != nil {
		return nil, err
	}
	if li.acq, err = w.NewStream(func() *logb.Schema { return laAcqSchema(d.name) }); err != nil {
		return nil, err
	}
	if li.logic, err = w.NewBatch(laLogicSchema(d.name, n, d.spec.names)); err != nil {
		return nil, err
	}
	for _, dec := range d.spec.decoders {
		b, err := w.NewBatch(laDecodedSchema(d.name, dec))
		if err != nil {
			return nil, err
		}
		li.decoded = append(li.decoded, b)
	}
	if li.viewStream, err = w.NewRackBatch(laViewSchema(d.name, n, d.spec.names, d.spec.decoders)); err != nil {
		return nil, err
	}
	if len(d.spec.decoders) > 0 {
		if li.notes, err = w.NewRackBatch(laNotesSchema(d.name)); err != nil {
			return nil, err
		}
	}
	return &inst{name: d.name, la: li}, nil
}

// The capture record layout, in bytes: t 0-7, seq 8-11, event 12, flags 13
// (connected bit 0, and known for rate, pre, length and run from bit 1),
// run.set 14, run.applied 15, state 16, then from 24 the three settings as set
// and the three as applied, and the error.
const (
	lcSeq       = 8
	lcEvent     = 12
	lcFlags     = 13
	lcRunSet    = 14
	lcRunApp    = 15
	lcState     = 16
	lcRateSet   = 24
	lcPreSet    = 32
	lcLenSet    = 40
	lcRateApp   = 48
	lcPreApp    = 56
	lcLenApp    = 64
	lcErr       = 72
	lcErrLen    = 96
	lcBytes     = lcErr + lcErrLen
	lcFieldConn = 3
	lcFieldRate = 4
	lcFieldPre  = 5
	lcFieldLen  = 6
	lcFieldRun  = 7
)

const laEventDesc = "1 a write was admitted, 2 the analyzer's answer to it, " +
	"3 a capture met its trigger or ended, 4 the board answered, 5 it stopped answering"

// laCaptureSchema is an analyzer's settings and what it is doing, <la>.capture.
func laCaptureSchema(name string) *logb.Schema {
	return record.Schema(name+".capture", 8*lcBytes, []logb.Field{
		u32("seq", lcSeq, "the request this record answers; 0 for what happened unasked"),
		u8("event", lcEvent, laEventDesc),
		held(bit("connected", lcFlags, 0, "the board is there")),
		held(bit("rate.known", lcFlags, 1, "rate.set has been set since the daemon started")),
		held(bit("pre.known", lcFlags, 2, "pre.set has been set since the daemon started")),
		held(bit("length.known", lcFlags, 3, "length.set has been set since the daemon started")),
		held(bit("run.known", lcFlags, 4, "run.set has been set since the daemon started")),
		guard(held(f64("rate.set", lcRateSet, "Hz", "the samples a second a client asked for")), lcFieldRate),
		guard(held(f64("pre.set", lcPreSet, "s", "the time to keep from before the trigger a client asked for")), lcFieldPre),
		guard(held(f64("length.set", lcLenSet, "s", "the length from the trigger on a client asked for")), lcFieldLen),
		guard(held(u8("run.set", lcRunSet, "what a client asked for: 0 stop, 1 one capture, 2 one after another")), lcFieldRun),
		guard(held(f64("rate.applied", lcRateApp, "Hz",
			"the samples a second of the capture under way, or of the next; a change waits for the one under way")), lcFieldConn),
		guard(held(f64("pre.applied", lcPreApp, "s", "the time kept from before the trigger, likewise")), lcFieldConn),
		guard(held(f64("length.applied", lcLenApp, "s", "the length from the trigger on, likewise")), lcFieldConn),
		guard(held(u8("run.applied", lcRunApp, "what is being done: 0 nothing, 1 one capture, 2 one after another")), lcFieldConn),
		guard(held(u8("state", lcState, "0 idle, 1 waiting for the trigger, 2 capturing")), lcFieldConn),
		str("error", lcErr, lcErrLen, "why the board stopped answering; empty for none"),
	}, map[string]string{
		"instrument": name,
		"source":     "the ktestd logic analyzer driver: requests as admitted, then what it did",
		"clock":      "userspace: the daemon's clock",
	})
}

// The trigger record layout: t 0-7, seq 8-11, event 12, flags 13 (connected bit
// 0), known 14-15 by channel, then each channel's condition as set from 16 and
// as applied from 32.
const (
	lgSeq   = 8
	lgEvent = 12
	lgFlags = 13
	lgKnown = 14
	lgSet   = 16
	lgApp   = 32
	lgBytes = 48

	lgFieldConn  = 3
	lgFieldKnown = 4 // channel 0's
)

// laTriggerSchema is the trigger, <la>.trigger: a condition for each channel,
// all of which must be met at one sample.
func laTriggerSchema(name string, channels int) *logb.Schema {
	fs := []logb.Field{
		u32("seq", lgSeq, "the request this record answers; 0 for what happened unasked"),
		u8("event", lgEvent, laEventDesc),
		held(bit("connected", lgFlags, 0, "the board is there")),
	}
	for ch := range uint32(channels) {
		fs = append(fs, held(bit(fmt.Sprintf("d%d.known", ch), lgKnown+ch/8, ch%8,
			fmt.Sprintf("d%d.set has been set since the daemon started", ch))))
	}
	for ch := range uint32(channels) {
		fs = append(fs, guard(held(u8(fmt.Sprintf("d%d.set", ch), lgSet+ch,
			"the condition a client asked for: "+laTrigDesc)), uint16(lgFieldKnown+ch)))
	}
	for ch := range uint32(channels) {
		fs = append(fs, guard(held(u8(fmt.Sprintf("d%d.applied", ch), lgApp+ch,
			"the condition of the capture under way, or of the next: "+laTrigDesc)), lgFieldConn))
	}
	return record.Schema(name+".trigger", 8*lgBytes, fs, map[string]string{
		"instrument": name,
		"source":     "the ktestd logic analyzer driver: requests as admitted, then what it did",
		"clock":      "userspace: the daemon's clock",
	})
}

// The account of a capture: t 0-7, run 8-11, event 12, end 13, flags 14
// (triggered bit 0, drift.known bit 1, dropped bit 2), changes 16-19, decoded 20-23,
// samples 24-31, then
// doubles, then the error.
const (
	lqRun        = 8
	lqEvent      = 12
	lqEnd        = 13
	lqFlags      = 14
	lqChanges    = 16
	lqDecoded    = 20
	lqSamples    = 24
	lqRate       = 32
	lqFirst      = 40
	lqLast       = 48
	lqUncertain  = 56
	lqDrift      = 64
	lqErr        = 72
	lqErrLen     = 96
	lqBytes      = lqErr + lqErrLen
	lqFieldDrift = 5
)

// laAcqSchema is the account of the captures, <la>.acq: one record for each,
// and one for each wait for a trigger that was cut short.
func laAcqSchema(name string) *logb.Schema {
	return record.Schema(name+".acq", 8*lqBytes, []logb.Field{
		u32("run", lqRun, "the run_id the changes were written under; one run a capture (§5.4)"),
		u8("event", lqEvent, "1 the capture is in this recording, 2 the wait for the trigger was cut short and a "+
			"trigger then would have been missed, 3 the capture failed and nothing was kept"),
		u8("end", lqEnd, "why it ended: 0 it was complete, 1 it was stopped, 2 the host did not keep up, "+
			"3 it reached the most changes kept. All but 0 are shorter than was asked, and good"),
		bit("triggered", lqFlags, 0, "it had a trigger, which is this record's time; otherwise its first sample is"),
		bit("drift.known", lqFlags, 1, "it was long enough to measure the board's clock"),
		bit("dropped", lqFlags, 2, "the rack's stream could not keep up and did not get its picture; this recording has it all the same"),
		u32("changes", lqChanges, "changes in it, not counting the first record, which is the inputs at its start"),
		u32("decoded", lqDecoded, "what the decoders read from it, characters and frames together, in the streams of their own"),
		{Name: "samples", BitOffset: 8 * lqSamples, BitWidth: 64, Type: logb.TypeUint, Desc: "samples it covers"},
		f64("rate", lqRate, "Hz", "the nominal samples a second"),
		f64("first", lqFirst, "s", "where its first sample lies from this record's time; negative before a trigger"),
		f64("last", lqLast, "s", "where it ends from this record's time"),
		f64("uncertainty", lqUncertain, "s",
			"how much earlier than recorded the whole capture may have been; the board stamps nothing"),
		guard(f64("drift", lqDrift, "ppm",
			"how much faster than its rate the board's clock ran against the daemon's; the times recorded allow for it"), lqFieldDrift),
		str("error", lqErr, lqErrLen, "why nothing was kept; empty for none"),
	}, map[string]string{
		"instrument": name,
		"source":     "the ktestd logic analyzer driver, one record a capture, written once its changes are",
		"kind":       "logic",
		"clock":      "userspace: the daemon's clock at the arrival of the samples, taken back to when they were sampled; see uncertainty",
	})
}

// The logic record layout: t 0-7, one bit a channel 8-9.
const (
	llBits  = 8
	llBytes = 10
)

// laLogicSchema is the captures, <la>.logic: the inputs at the start of each,
// and then at every sample that differs from the one before it.
func laLogicSchema(name string, channels int, names []string) *logb.Schema {
	var fs []logb.Field
	for ch := range uint32(channels) {
		desc := fmt.Sprintf("input %d", ch)
		if int(ch) < len(names) && names[ch] != "" {
			desc += ": " + names[ch]
		}
		fs = append(fs, bit(fmt.Sprintf("d%d", ch), llBits+ch/8, ch%8, desc))
	}
	return record.Schema(name+".logic", 8*llBytes, fs, map[string]string{
		"instrument": name,
		"kind":       "logic",
		"names":      strings.Join(names, " "),
		"source": "the inputs at a capture's start and at every sample that differs from the one before; " +
			"between two records of a run they did not change, and between two runs nothing is known",
		"clock": "userspace: the daemon's clock at the arrival of the samples, taken back to when they were sampled; see " + name + ".acq",
	})
}

// laCheck refuses, before it is numbered, a setting the board does not have.
func laCheck(in *inst, r *request) error {
	bad := func(format string, a ...any) error {
		return fmt.Errorf("%w: %s", errLaRefused, fmt.Sprintf(format, a...))
	}
	whole := r.value == math.Trunc(r.value) && r.value >= 0
	switch {
	case r.part == "trigger":
		if !whole || r.value > ltEither {
			return bad("a trigger condition is %s", laTrigDesc)
		}
		return nil
	case r.what == "run":
		if !whole || r.value > runRepeat {
			return bad("run is 0 stop, 1 one capture, 2 one after another")
		}
		return nil
	case r.what == "rate" && (!whole || r.value > 1e12):
		return bad("a rate is a whole number of samples a second")
	}
	if err := in.la.applied.with(r.part, r.what, r.value).check(in.la.drv.spec.wide); err != nil {
		return bad("%v", err)
	}
	return nil
}

// laSet records an admitted write and hands it to the analyzer.
func (l *loop) laSet(in *inst, r *request, t time.Time) reply {
	a := in.la
	if r.part == "capture" && r.what == "run" {
		a.setRun = uint8(r.value)
	} else {
		a.set = a.set.with(r.part, r.what, r.value)
	}
	if r.part == "trigger" {
		a.knownTrg |= 1 << laInput(r.what)
		l.laTrigger(in, t, l.seq, evRequested)
	} else {
		for i, q := range laQuantities {
			if q == r.what {
				a.known[i] = true
			}
		}
		l.laCapture(in, t, l.seq, evRequested, "")
	}
	a.drv.cmds <- laCmd{part: r.part, what: r.what, value: r.value, seq: l.seq, reply: r.reply}
	return reply{deferred: true}
}

// laEvent records what an analyzer reported.
func (l *loop) laEvent(e laEvent) {
	in := l.insts[e.d.name]
	a := in.la
	var err error
	switch e.kind {
	case leConnected:
		in.connected = true
		err = l.w.Meta("la."+in.name+".idn", e.idn)
	case leDisconnected:
		in.connected = false
		a.run, a.state = runStop, laIdle
		msg := "not answering"
		if e.err != nil {
			msg = strings.TrimPrefix(e.err.Error(), "la: ")
		}
		l.laCapture(in, e.t, 0, evDisconnected, msg)
		l.laTrigger(in, e.t, 0, evDisconnected)
	case leState:
		changed := a.applied.trig != e.applied.trig
		a.applied, a.run, a.state = e.applied, e.run, e.state
		l.laCapture(in, e.t, e.seq, e.why, "")
		// The trigger has a stream of its own, written when there is something
		// to say of it.
		if changed || e.why == evConnected {
			l.laTrigger(in, e.t, e.seq, e.why)
		}
	case leBegin:
		a.index++
		err = l.w.BeginAcq(e.t, &record.Acq{RunID: e.runID, Index: a.index, Params: e.params}, false)
	case leChunk:
		to := a.logic
		if e.dec > 0 {
			to = a.decoded[e.dec-1]
		}
		err = l.w.WriteBatch(e.base, to, e.runID, e.recs)
	case leEnd:
		if e.runID != 0 {
			l.w.EndAcq(e.runID, false)
			a.view = &laView{t: e.t, base: e.base, recs: e.view, notes: e.notes,
				acq: &record.Acq{RunID: e.runID, Index: a.index, Params: e.params}}
			e.acq.dropped = !l.laShow(a, a.view)
		}
		l.laAcqRecord(in, e.t, e.runID, e.acq)
	}
	if err != nil {
		fatalf("write: %v", err)
	}
}

func (l *loop) laCapture(in *inst, t time.Time, seq uint32, why uint8, msg string) {
	a := in.la
	err := l.w.Write(t, a.capture, func(rec []byte) {
		le := binary.LittleEndian
		le.PutUint32(rec[lcSeq:], seq)
		rec[lcEvent] = why
		if in.connected {
			rec[lcFlags] = 1
		}
		for i, k := range a.known {
			if k {
				rec[lcFlags] |= 2 << i
			}
		}
		rec[lcRunSet], rec[lcRunApp], rec[lcState] = a.setRun, a.run, a.state
		for i, v := range []float64{
			float64(a.set.rate), a.set.pre.Seconds(), a.set.length.Seconds(),
			float64(a.applied.rate), a.applied.pre.Seconds(), a.applied.length.Seconds(),
		} {
			le.PutUint64(rec[lcRateSet+8*i:], math.Float64bits(v))
		}
		copy(rec[lcErr:lcErr+lcErrLen], truncate(msg, lcErrLen))
	})
	if err != nil {
		fatalf("write: %v", err)
	}
}

func (l *loop) laTrigger(in *inst, t time.Time, seq uint32, why uint8) {
	a := in.la
	err := l.w.Write(t, a.trigger, func(rec []byte) {
		le := binary.LittleEndian
		le.PutUint32(rec[lgSeq:], seq)
		rec[lgEvent] = why
		if in.connected {
			rec[lgFlags] = 1
		}
		le.PutUint16(rec[lgKnown:], a.knownTrg)
		copy(rec[lgSet:], a.set.trig[:])
		copy(rec[lgApp:], a.applied.trig[:])
	})
	if err != nil {
		fatalf("write: %v", err)
	}
}

func (l *loop) laAcqRecord(in *inst, t time.Time, run uint32, a laAcq) {
	err := l.w.Write(t, in.la.acq, func(rec []byte) {
		le := binary.LittleEndian
		le.PutUint32(rec[lqRun:], run)
		rec[lqEvent], rec[lqEnd] = a.event, byte(a.end)
		if a.triggered {
			rec[lqFlags] |= 1
		}
		if a.haveDrift {
			rec[lqFlags] |= 2
		}
		if a.dropped {
			rec[lqFlags] |= 4
		}
		le.PutUint32(rec[lqChanges:], a.changes)
		le.PutUint32(rec[lqDecoded:], a.decoded)
		le.PutUint64(rec[lqSamples:], a.samples)
		for i, v := range []float64{a.rate, a.first.Seconds(), a.last.Seconds(), a.uncertainty.Seconds(), a.drift} {
			le.PutUint64(rec[lqRate+8*i:], math.Float64bits(v))
		}
		copy(rec[lqErr:lqErr+lqErrLen], truncate(a.msg, lqErrLen))
	})
	if err != nil {
		fatalf("write: %v", err)
	}
}
