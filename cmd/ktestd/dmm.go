//go:build linux

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/trukeio/logb"

	"github.com/trukeio/ktest/dmm"
	"github.com/trukeio/ktest/record"
)

// A dmm is one multimeter as the daemon drives it, a FNIRSI TMP-610S on its USB
// serial port: a goroutine owns the port, as one owns each supply, so that a
// meter unplugged mid-answer holds up nothing else.
//
// A multimeter is an input. Reading one harms nothing, so it is polled whether
// or not anyone holds it; what is leased and armed is its two settings, the
// mode and the range, which are the one thing a client can change on it. They
// are kept in §4's accounts as a supply's setpoints are: what was asked for,
// and what the meter reports holding, which is read from its next reading and
// never from the OK FUNC answers with — the firmware answers OK to names it
// does not select.
//
// Disarming has nothing to switch off: the meter is left in the mode it is in.
type dmmDriver struct {
	name string
	path string
	poll time.Duration

	// cmds carries admitted writes; only the loop sends on it, after checking
	// there is room.
	cmds   chan dmmCmd
	events chan<- dmmEvent
}

// A dmmSpec is one -dmm flag: name=/dev/ttyACM0.
type dmmSpec struct {
	name string
	path string
}

type dmmFlags []dmmSpec

func (f *dmmFlags) String() string {
	var s []string
	for _, x := range *f {
		s = append(s, x.name+"="+x.path)
	}
	return strings.Join(s, " ")
}

func (f *dmmFlags) Set(v string) error {
	name, path, ok := strings.Cut(v, "=")
	if !ok || name == "" || path == "" {
		return errors.New(`want name=device, e.g. dmm1=/dev/ttyACM0`)
	}
	if !validInstName(name) {
		return fmt.Errorf("multimeter name %q: up to 16 letters, digits, '-' or '_'", name)
	}
	for _, x := range *f {
		if x.name == name {
			return fmt.Errorf("multimeter %s is named twice", name)
		}
	}
	*f = append(*f, dmmSpec{name: name, path: path})
	return nil
}

// validInstName says whether a name can begin a channel's name: no dot, which
// separates the parts of one, and short enough for the recording.
func validInstName(name string) bool {
	return len(name) <= 16 && strings.IndexFunc(name, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	}) < 0
}

// dmmPart is the one part of a multimeter that can be set, and its quantities:
// dmm1.func.mode.set and dmm1.func.range.set.
const dmmPart = "func"

var dmmQuantities = []string{"mode", "range"}

type dmmCmd struct {
	what  string // "mode" or "range"
	value float64
	seq   uint32
	reply chan reply
}

// funcState is a meter's mode and range: as a client asked for them, or as
// the meter reports holding them.
type funcState struct {
	mode dmm.Mode
	rng  float64 // 0 AUTO, -1 AUTO+, else the full scale; NaN for a range not known
}

func (a funcState) same(b funcState) bool {
	return a.mode == b.mode && (a.rng == b.rng || math.IsNaN(a.rng) && math.IsNaN(b.rng))
}

type dmmEventKind int

const (
	deConnected dmmEventKind = iota
	deDisconnected
	deFunc    // the mode and range, as read back
	deReading // one reading
)

// What caused a multimeter's func record, beyond the supply's events.
const (
	evAway = 7 // the meter left its multimeter screen: it answers DEVICESN? and nothing else
	evBack = 8 // it is back on it
)

type dmmEvent struct {
	d      *dmmDriver
	kind   dmmEventKind
	t      time.Time
	seq    uint32
	why    uint8
	state  funcState
	screen bool // on the multimeter screen
	r      dmm.Reading
	idn    string
	serial string
	err    error
}

var (
	errDmmNotConnected = errors.New("the multimeter is not connected")
	errDmmBusy         = errors.New("the multimeter has too many writes waiting; try again")
	errDmmInstrument   = errors.New("the multimeter stopped answering")
	errDmmAway         = errors.New("the multimeter is not on its multimeter screen, and takes no commands there")
	errDmmRefused      = errors.New("the multimeter cannot do that")
)

// run owns the port until stop is closed.
func (d *dmmDriver) run(stop <-chan struct{}) {
	var m *dmm.Meter
	var last funcState
	screen := true
	var retry <-chan time.Time = time.After(0)
	reported := false
	tick := time.NewTicker(d.poll)
	defer tick.Stop()

	emit := func(e dmmEvent) {
		e.d = d
		if e.t.IsZero() {
			e.t = time.Now()
		}
		e.screen = screen
		select {
		case d.events <- e:
		case <-stop:
		}
	}
	drop := func(err error) {
		if m != nil {
			m.Close()
			m = nil
		}
		if !reported {
			emit(dmmEvent{kind: deDisconnected, err: err})
			reported = true
		}
		retry = time.After(2 * time.Second)
	}
	// read takes one reading and records it, and the mode and range with it
	// when they are not what they were: a button pressed on the meter is in the
	// recording as well as a FUNC sent to it. A meter that does not answer is
	// asked for its serial number, which it answers on every screen, to tell a
	// meter that left the multimeter screen from one that has gone.
	read := func(why uint8, seq uint32, msg string) error {
		r, err := m.Read()
		if errors.Is(err, dmm.ErrNoAnswer) {
			if _, serr := m.Serial(); serr != nil {
				return err
			}
			if screen {
				screen = false
				emit(dmmEvent{kind: deFunc, why: evAway, state: last, err: errDmmAway})
			}
			return errDmmAway
		}
		if err != nil {
			return err
		}
		st := funcState{mode: r.Mode, rng: r.Range}
		if !screen {
			screen = true
			emit(dmmEvent{kind: deFunc, why: evBack, state: st})
		} else if why != evReadback || !st.same(last) {
			var e error
			if msg != "" {
				e = errors.New(msg)
			}
			emit(dmmEvent{kind: deFunc, why: why, seq: seq, state: st, err: e})
		}
		last = st
		emit(dmmEvent{kind: deReading, r: r})
		return nil
	}
	do := func(cmd dmmCmd) {
		var err error
		switch {
		case m == nil:
			err = errDmmNotConnected
		case !screen:
			err = errDmmAway
		default:
			mode, rng := dmm.Mode(cmd.value), 0.0
			if cmd.what == "range" {
				mode, rng = last.mode, cmd.value
			}
			ferr := m.SetFunc(mode, rng)
			var refused *dmm.Refused
			msg := ""
			switch {
			case ferr == nil:
			case errors.As(ferr, &refused) || !errors.Is(ferr, dmm.ErrNoAnswer) && !isIOError(ferr):
				// The meter's ERR, or a name it would take and not select:
				// nothing was changed, and the readback says what it holds.
				msg = strings.TrimPrefix(ferr.Error(), "dmm: ")
				err = fmt.Errorf("%w: %s", errDmmRefused, msg)
			default:
				err = ferr
			}
			rerr := read(evApplied, cmd.seq, msg)
			switch {
			case errors.Is(rerr, errDmmAway):
				err = errDmmAway
			case err == nil:
				err = rerr
			}
			if err != nil && !errors.Is(err, errDmmRefused) && !errors.Is(err, errDmmAway) {
				drop(err)
				err = fmt.Errorf("%w: %v", errDmmInstrument, err)
			}
		}
		if cmd.reply != nil {
			cmd.reply <- reply{seq: cmd.seq, err: err}
		}
	}

	for {
		select {
		case <-stop:
			if m != nil {
				m.Close()
			}
			return

		case <-retry:
			retry = nil
			c, err := dmm.Open(d.path, time.Second)
			if err == nil {
				var idn, sn string
				if idn, err = c.Identify(); err == nil {
					sn, err = c.Serial()
				}
				if err == nil {
					m, reported, screen = c, false, true
					emit(dmmEvent{kind: deConnected, idn: idn, serial: sn})
					last = funcState{rng: math.NaN()}
					if err = read(evConnected, 0, ""); err == nil || errors.Is(err, errDmmAway) {
						continue
					}
				} else {
					c.Close()
				}
			}
			drop(err)

		case cmd := <-d.cmds:
			do(cmd)

		case <-tick.C:
			if m == nil {
				continue
			}
			if err := read(evReadback, 0, ""); err != nil && !errors.Is(err, errDmmAway) {
				drop(err)
			}
		}
	}
}

// isIOError says whether an error is the port's rather than the meter's.
func isIOError(err error) bool {
	var pe interface{ Timeout() bool }
	return errors.As(err, &pe) || strings.Contains(err.Error(), "file already closed") ||
		strings.Contains(err.Error(), "input/output error")
}

// dmmInst is a multimeter as the loop records it.
type dmmInst struct {
	drv      *dmmDriver
	fn, meas *teeStream
	set      funcState
	known    [2]bool // whether mode and range have been set since the daemon started
	applied  funcState
	screen   bool
}

// The func record layout, in bytes: t 0–7, seq 8–11, event 12, flags 13
// (connected bit 0, screen bit 1, mode.known bit 2, range.known bit 3),
// mode.set 16–23, range.set 24–31, mode.applied 32–39, range.applied 40–47,
// error 48–111.
const (
	dfSeq        = 8
	dfEvent      = 12
	dfFlags      = 13
	dfModeSet    = 16
	dfRangeSet   = 24
	dfModeApp    = 32
	dfRangeApp   = 40
	dfErr        = 48
	dfErrLen     = 64
	dfBytes      = dfErr + dfErrLen
	dfFieldConn  = 3
	dfFieldModeK = 5
	dfFieldRngK  = 6
)

// modeDesc lists the modes by number, for a reader of the recording.
func modeDesc() string {
	var s []string
	for _, i := range dmm.Modes {
		s = append(s, fmt.Sprintf("%d %s", i.Mode, i.Name))
	}
	return strings.Join(s, ", ")
}

// dmmFuncSchema is a multimeter's settings, <dmm>.func, with what a client
// asked for beside what the meter reports holding.
func dmmFuncSchema(name string) *logb.Schema {
	rangeDesc := "0 AUTO, -1 AUTO+, else the range's full scale in the mode's unit: 6 is the 6 V range of DCV"
	return record.Schema(name+".func", 8*dfBytes, []logb.Field{
		u32("seq", dfSeq, "the request this record answers; 0 for what the meter reported unasked"),
		u8("event", dfEvent, "1 a write was admitted, 2 the meter's readback after it, 3 a reading found the mode or "+
			"range changed, 4 the meter answered, 5 it stopped answering, 7 it left its multimeter screen, 8 it came back"),
		held(bit("connected", dfFlags, 0, "the meter is answering")),
		held(bit("screen", dfFlags, 1, "the meter is on its multimeter screen, the one that takes commands")),
		held(bit("mode.known", dfFlags, 2, "mode.set has been set since the daemon started")),
		held(bit("range.known", dfFlags, 3, "range.set has been set since the daemon started")),
		guard(held(f64("mode.set", dfModeSet, "", "the mode a client asked for: "+modeDesc())), dfFieldModeK),
		guard(held(f64("range.set", dfRangeSet, "", "the range a client asked for, "+rangeDesc+
			"; a change of mode asks for AUTO")), dfFieldRngK),
		guard(held(f64("mode.applied", dfModeApp, "", "the mode the meter's reading names; 0 one this daemon does not know")),
			dfFieldConn),
		guard(held(f64("range.applied", dfRangeApp, "", "the range the meter's reading names, "+rangeDesc)), dfFieldConn),
		str("error", dfErr, dfErrLen, "what the meter refused, or why it stopped answering; empty for none"),
	}, map[string]string{
		"instrument": name,
		"source":     "the ktestd multimeter driver: requests as admitted, then the mode and range of the meter's next reading",
		"clock":      "userspace: the daemon's clock when it asked or was answered",
	})
}

// The reading record layout, in bytes: t 0–7, flags 8 (valid bit 0, over bit
// 1), mode 9, value 16–23, range 24–31, display 32–63, unit 64–71, mode name
// 72–79, range name 80–95.
const (
	dmFlags      = 8
	dmMode       = 9
	dmValue      = 16
	dmRange      = 24
	dmDisplay    = 32
	dmDisplayLen = 32
	dmUnit       = 64
	dmUnitLen    = 8
	dmModeName   = 72
	dmModeLen    = 8
	dmRangeName  = 80
	dmRangeLen   = 16
	dmBytes      = dmRangeName + dmRangeLen
	dmFieldValid = 1
)

// dmmMeasSchema is a multimeter's readings, <dmm>.meas: the meter's screen as
// it sent it, and the number that text is.
func dmmMeasSchema(name string) *logb.Schema {
	return record.Schema(name+".meas", 8*dmBytes, []logb.Field{
		bit("valid", dmFlags, 0, "value holds a number: the reading was neither over range nor unreadable"),
		bit("over", dmFlags, 1, "the meter shows OL: the input is beyond the range"),
		guard(f64("value", dmValue, "", "the reading in unit, its SI prefix taken out: 2.38mV is 0.00238"), dmFieldValid),
		u8("mode", dmMode, "the mode the reading was taken in: "+modeDesc()),
		f64("range", dmRange, "", "the range it was taken on: 0 AUTO, -1 AUTO+, else the full scale; NaN unknown"),
		str("display", dmDisplay, dmDisplayLen, "the text on the meter's screen, as DATA:LAST? gave it"),
		str("unit", dmUnit, dmUnitLen, "the unit of value: V, A, Ω, F, Hz or °C"),
		str("mode.name", dmModeName, dmModeLen, "the mode as the meter spelt it"),
		str("range.name", dmRangeName, dmRangeLen, "the range as the meter spelt it"),
	}, map[string]string{
		"instrument": name,
		"source":     "the meter's DATA:LAST? answer, polled; it takes a new reading 2.5 times a second",
		"clock":      "userspace: the daemon's clock when the answer arrived",
	})
}

// dmmCheck refuses, before it is numbered, a write no meter could carry out:
// a mode there is not, one FUNC cannot select, or a range the mode in force
// does not have. What is left is the meter's to refuse.
func dmmCheck(in *inst, r *request) error {
	d := in.dmm
	switch r.what {
	case "mode":
		if r.value != math.Trunc(r.value) {
			return fmt.Errorf("%w: a mode is a whole number: %s", errDmmRefused, modeDesc())
		}
		_, err := dmm.FuncCommand(dmm.Mode(r.value), 0)
		if err != nil {
			return fmt.Errorf("%w: %s", errDmmRefused, strings.TrimPrefix(err.Error(), "dmm: "))
		}
	case "range":
		if _, ok := d.applied.mode.Info(); !ok {
			return fmt.Errorf("%w: the meter's mode is not known yet, and a range belongs to a mode", errDmmRefused)
		}
		if _, err := dmm.FuncCommand(d.applied.mode, r.value); err != nil {
			return fmt.Errorf("%w: %s", errDmmRefused, strings.TrimPrefix(err.Error(), "dmm: "))
		}
	}
	return nil
}

// dmmSet records an admitted write and hands it to the meter.
func (l *loop) dmmSet(in *inst, r *request, t time.Time) reply {
	d := in.dmm
	switch r.what {
	case "mode":
		// A mode is selected on its AUTO range, so the range asked for is AUTO.
		d.set.mode, d.known[0] = dmm.Mode(r.value), true
		d.set.rng, d.known[1] = 0, true
	case "range":
		d.set.rng, d.known[1] = r.value, true
	}
	l.dmmFunc(in, t, l.seq, evRequested, "")
	d.drv.cmds <- dmmCmd{what: r.what, value: r.value, seq: l.seq, reply: r.reply}
	return reply{deferred: true}
}

// dmmEvent records what a meter reported.
func (l *loop) dmmEvent(e dmmEvent) {
	in := l.insts[e.d.name]
	d := in.dmm
	d.screen = e.screen
	switch e.kind {
	case deConnected:
		in.connected = true
		if err := l.w.Meta("dmm."+in.name+".idn", e.idn); err != nil {
			fatalf("write: %v", err)
		}
		if err := l.w.Meta("dmm."+in.name+".serial", e.serial); err != nil {
			fatalf("write: %v", err)
		}
	case deDisconnected:
		in.connected = false
		msg := "not answering"
		if e.err != nil {
			msg = e.err.Error()
		}
		l.dmmFunc(in, e.t, 0, evDisconnected, msg)
	case deFunc:
		d.applied = e.state
		msg := ""
		if e.err != nil {
			msg = e.err.Error()
		}
		l.dmmFunc(in, e.t, e.seq, e.why, msg)
	case deReading:
		l.dmmReading(in, e.t, e.r)
	}
}

func (l *loop) dmmFunc(in *inst, t time.Time, seq uint32, why uint8, msg string) {
	d := in.dmm
	err := l.w.Write(t, d.fn, func(rec []byte) {
		le := binary.LittleEndian
		le.PutUint32(rec[dfSeq:], seq)
		rec[dfEvent] = why
		var fl byte
		for b, on := range []bool{in.connected, in.connected && d.screen, d.known[0], d.known[1]} {
			if on {
				fl |= 1 << b
			}
		}
		rec[dfFlags] = fl
		le.PutUint64(rec[dfModeSet:], math.Float64bits(float64(d.set.mode)))
		le.PutUint64(rec[dfRangeSet:], math.Float64bits(d.set.rng))
		le.PutUint64(rec[dfModeApp:], math.Float64bits(float64(d.applied.mode)))
		le.PutUint64(rec[dfRangeApp:], math.Float64bits(d.applied.rng))
		copy(rec[dfErr:dfErr+dfErrLen], truncate(msg, dfErrLen))
	})
	if err != nil {
		fatalf("write: %v", err)
	}
}

func (l *loop) dmmReading(in *inst, t time.Time, r dmm.Reading) {
	err := l.w.Write(t, in.dmm.meas, func(rec []byte) {
		le := binary.LittleEndian
		var fl byte
		if r.Valid {
			fl |= 1
		}
		if r.Over {
			fl |= 2
		}
		rec[dmFlags] = fl
		rec[dmMode] = byte(r.Mode)
		le.PutUint64(rec[dmValue:], math.Float64bits(r.Value))
		le.PutUint64(rec[dmRange:], math.Float64bits(r.Range))
		copy(rec[dmDisplay:dmDisplay+dmDisplayLen], truncate(r.Display, dmDisplayLen))
		copy(rec[dmUnit:dmUnit+dmUnitLen], truncate(r.Unit, dmUnitLen))
		copy(rec[dmModeName:dmModeName+dmModeLen], truncate(r.ModeTxt, dmModeLen))
		copy(rec[dmRangeName:dmRangeName+dmRangeLen], truncate(r.RangeTx, dmRangeLen))
	})
	if err != nil {
		fatalf("write: %v", err)
	}
}
