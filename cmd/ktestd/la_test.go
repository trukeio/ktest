//go:build linux

package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/trukeio/logb"

	"github.com/trukeio/ktest/la"
	"github.com/trukeio/ktest/record"
	"github.com/trukeio/ktest/stream"
)

func TestLaFlag(t *testing.T) {
	var f laFlags
	for _, ok := range []string{
		"la1=usb", "la2=usb:1-5.4,wide,rate=12M,pre=1ms,length=2s,names=tx+rx",
		"la3=sim:uart:115200:hello+square:1000",
		"la5=usb,decode=uart:d0:115200+can:d12:500k/2M,wide",
	} {
		if err := f.Set(ok); err != nil {
			t.Errorf("-la %q: %v", ok, err)
		}
	}
	if s := f[1]; s.port != "1-5.4" || !s.wide || s.init.rate != 12_000_000 || s.init.pre != time.Millisecond ||
		s.init.length != 2*time.Second || len(s.names) != 2 || s.channels() != 16 {
		t.Errorf("la2 parsed as %+v", s)
	}
	for _, bad := range []string{
		"la1=usb", "la4", "la4=net:x", "la4=usb,rate=24M,wide", "la4=usb,rate=7M", "la4=usb,length=0s", "la4=usb,pre=-1s",
		"la4=sim:nosuch", "la4=usb,nosuch=1", "a.b=usb", "la4=usb,wide=1", "la4=usb,names=a+b+c+d+e+f+g+h+i",
		"la4=usb,decode=", "la4=usb,decode=uart:d0", "la4=usb,decode=can:d8:500k", "la4=usb,decode=uart:d0:9600+uart:d0:19200",
	} {
		if err := f.Set(bad); err == nil {
			t.Errorf("-la %q was accepted", bad)
		}
	}
}

// laRig is a driver and the loop that records it, without the control plane:
// set is a write already admitted.
type laRig struct {
	t      *testing.T
	l      *loop
	in     *inst
	events chan laEvent
	stop   chan struct{}
	ended  chan struct{}
	file   *bytes.Buffer
}

func newLaRig(t *testing.T, flag string) *laRig {
	t.Helper()
	var f laFlags
	if err := f.Set(flag); err != nil {
		t.Fatal(err)
	}
	r := &laRig{t: t, events: make(chan laEvent, 4), stop: make(chan struct{}), ended: make(chan struct{}), file: &bytes.Buffer{}}
	mk := func(w io.Writer) *record.Writer {
		rw, err := record.New(w, record.Config{Bus: "bench", NoBus: true, Segment: 200 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		return rw
	}
	w := &tee{file: mk(r.file), rack: mk(io.Discard), sub: mk(io.Discard)}
	d := &laDriver{name: f[0].name, spec: f[0], runBase: laRunBase(0), cmds: make(chan laCmd, 4), events: r.events}
	var err error
	if r.in, err = newLaInst(w, d); err != nil {
		t.Fatal(err)
	}
	r.l = &loop{w: w, insts: map[string]*inst{d.name: r.in}}
	go func() { defer close(r.ended); d.run(r.stop) }()
	r.until("connected", func() bool { return r.in.connected })
	return r
}

// until takes events until ok holds.
func (r *laRig) until(what string, ok func() bool) {
	r.t.Helper()
	limit := time.After(10 * time.Second)
	for !ok() {
		select {
		case e := <-r.events:
			r.l.laEvent(e)
		case <-limit:
			r.t.Fatalf("not %s after 10 s", what)
		}
	}
}

func (r *laRig) set(part, what string, v float64) {
	r.t.Helper()
	req := &request{part: part, what: what, value: v, reply: make(chan reply, 1)}
	if err := laCheck(r.in, req); err != nil {
		r.t.Fatal(err)
	}
	r.l.seq++
	r.l.laSet(r.in, req, time.Now())
	r.until(part+"."+what+" answered", func() bool { return len(req.reply) == 1 })
	if rep := <-req.reply; rep.err != nil {
		r.t.Fatal(rep.err)
	}
}

// taken says whether a capture has come in and nothing more is being done. Idle
// alone may be from before it: a write is answered before its events are taken.
func (r *laRig) taken() bool { return r.in.la.view != nil && r.idle() }

func (r *laRig) idle() bool { return r.in.la.state == laIdle && r.in.la.run == runStop }

// laRec is a record as a reader of the file has it.
type laRec struct {
	run uint32
	t   int64 // ns, on the recording's axis
	v   map[string]any
}

// close ends the recording and reads it back, by stream.
func (r *laRig) close() map[string][]laRec {
	r.t.Helper()
	close(r.stop)
	<-r.ended
	if err := r.l.w.Close(); err != nil {
		r.t.Fatal(err)
	}
	rd, err := logb.NewReader(bytes.NewReader(r.file.Bytes()))
	if err != nil {
		r.t.Fatal(err)
	}
	out := map[string][]laRec{}
	for {
		b, err := rd.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			r.t.Fatal(err)
		}
		for i := range int(b.Count) {
			rec := laRec{run: b.RunID, v: map[string]any{}}
			for f, fd := range b.Schema.Fields {
				v, err := b.Value(i, f)
				if errors.Is(err, logb.ErrFieldAbsent) {
					continue
				}
				if err != nil {
					r.t.Fatal(err)
				}
				rec.v[fd.Name] = v
			}
			ax, err := b.Axis(i)
			if err != nil {
				r.t.Fatal(err)
			}
			rec.t = int64(ax)
			out[b.Schema.Name] = append(out[b.Schema.Name], rec)
		}
	}
}

// A capture in the recording is held to the signals that were on the inputs:
// every record's bits, the spacing of the edges, and its account.
func TestLaCaptureIsRecorded(t *testing.T) {
	// 50 kHz gives 100000 changes a second: more than one piece of the capture.
	r := newLaRig(t, "la1=sim:square:50000+square:100,rate=1M,length=400ms")
	r.set("trigger", "d1", ltRise)
	r.set("capture", "pre", 0.002)
	r.set("capture", "run", runOnce)
	r.until("done", r.taken)
	got := r.close()

	acq := got["la1.acq"]
	if len(acq) != 1 {
		t.Fatalf("%d accounts of one capture", len(acq))
	}
	a := acq[0]
	recs := got["la1.logic"]
	if a.v["event"] != uint64(lqRecorded) || a.v["end"] != uint64(la.Complete) || a.v["triggered"] != true ||
		a.v["samples"] != uint64(402_000) || a.v["rate"] != 1e6 || a.v["first"] != -0.002 || a.v["last"] != 0.4 {
		t.Errorf("account: %v", a.v)
	}
	if n := a.v["changes"].(uint64); int(n)+1 != len(recs) || len(recs) <= 2*laChunk {
		t.Errorf("%d records, and the account says %d changes", len(recs), n)
	}
	if u := a.v["uncertainty"].(float64); u < 0 || u > 0.1 {
		t.Errorf("uncertainty %v s", u)
	}
	// The trigger is d1's first rise, 5 ms into the stream, so a record's
	// place in the stream is its time from the account's, plus that.
	for i, x := range recs {
		if x.run != uint32(a.v["run"].(uint64)) {
			t.Fatalf("record %d is of run %d", i, x.run)
		}
		n := uint64((x.t-a.t)/1000 + 5000)
		if (x.t-a.t)%1000 != 0 {
			t.Fatalf("record %d is %d ns from the trigger, between samples", i, x.t-a.t)
		}
		if x.v["d0"] != la.Square(50000)(n, 1e6) || x.v["d1"] != la.Square(100)(n, 1e6) || x.v["d2"] != false {
			t.Fatalf("record %d, sample %d: %v", i, n, x.v)
		}
		if i > 1 && x.t-recs[i-1].t != 10_000 {
			t.Fatalf("records %d and %d are %d ns apart", i-1, i, x.t-recs[i-1].t)
		}
	}
	if d := recs[0].t - a.t; d != -2_000_000 {
		t.Errorf("the first record is %d ns from the trigger", d)
	}
}

func TestLaSettingsAndRuns(t *testing.T) {
	r := newLaRig(t, "la1=sim:square:1000,length=50ms")
	a := r.in.la

	// Repeated captures, until stopped, each a run of its own.
	r.set("capture", "run", runRepeat)
	r.until("three captures", func() bool { return a.index >= 3 })
	r.set("capture", "run", runStop)
	r.until("idle", r.idle)
	n := a.index

	// Waiting for a trigger that never comes; a setting restarts the wait, and
	// a stop leaves nothing behind.
	r.set("trigger", "d5", ltHigh)
	r.set("capture", "run", runOnce)
	if a.state != laWaiting {
		t.Errorf("state %d with an unmet trigger", a.state)
	}
	r.set("capture", "rate", 2_000_000)
	if a.state != laWaiting || a.applied.rate != 2_000_000 || a.run != runOnce {
		t.Errorf("after a change of rate: state %d, %+v, run %d", a.state, a.applied, a.run)
	}
	r.set("capture", "run", runStop)
	if !r.idle() || a.index != n {
		t.Errorf("a wait that was stopped: state %d, %d captures, want %d", a.state, a.index, n)
	}

	// A setting changed during a capture is applied to the next.
	r.set("trigger", "d5", ltNone)
	r.set("capture", "length", 0.3)
	r.set("capture", "run", runOnce)
	r.set("capture", "rate", 1_000_000)
	if a.applied.rate != 2_000_000 || a.set.rate != 1_000_000 {
		t.Errorf("during a capture: applied %d, set %d", a.applied.rate, a.set.rate)
	}
	r.until("done", r.taken)
	if a.applied.rate != 1_000_000 {
		t.Errorf("after it: applied %d", a.applied.rate)
	}

	for _, bad := range []request{
		{part: "capture", what: "rate", value: 7e6}, {part: "capture", what: "rate", value: 48e6},
		{part: "capture", what: "rate", value: 1e300}, {part: "capture", what: "length", value: 0},
		{part: "capture", what: "length", value: 1e300}, {part: "capture", what: "pre", value: 1e6},
		{part: "capture", what: "run", value: 3}, {part: "capture", what: "run", value: 0.5},
		{part: "trigger", what: "d0", value: 6},
	} {
		if err := laCheck(r.in, &bad); !errors.Is(err, errLaRefused) {
			t.Errorf("%s.%s = %v: %v", bad.part, bad.what, bad.value, err)
		}
	}

	got := r.close()
	acq := got["la1.acq"]
	if len(acq) != int(a.index) {
		t.Errorf("%d accounts of %d captures", len(acq), a.index)
	}
	runs := map[uint64]bool{}
	for _, x := range acq {
		runs[x.v["run"].(uint64)] = true
	}
	if len(runs) != len(acq) {
		t.Errorf("%d run ids for %d captures", len(runs), len(acq))
	}
	if last := acq[len(acq)-1]; last.v["rate"] != 2e6 || last.v["samples"] != uint64(600_000) {
		t.Errorf("the last capture: %v", last.v)
	}
	// Nothing had been set before the first write, and the records say so.
	first := got["la1.capture"][0]
	if _, ok := first.v["rate.set"]; ok || first.v["rate.applied"] != 1e6 || first.v["connected"] != true {
		t.Errorf("the first record: %v", first.v)
	}
	trig := got["la1.trigger"]
	if x := trig[1]; x.v["d5.set"] != uint64(ltHigh) || x.v["d5.known"] != true {
		t.Errorf("the trigger as set: %v", x.v)
	} else if _, ok := x.v["d4.set"]; ok {
		t.Errorf("d4.set is there, and nobody set it")
	}
	if x := trig[len(trig)-1]; x.v["d5.applied"] != uint64(ltNone) {
		t.Errorf("the trigger at the end: %v", x.v)
	}
}

// A board whose clock runs fast by a measured amount is placed by the rate it
// really ran at.
func TestLaTimes(t *testing.T) {
	c := &la.Capture{Config: la.Config{Rate: 24_000_000}, Latest: time.Unix(1000, 0), HaveDrift: true, Drift: 100}
	got := timesOf(c).at(24_000_000 * 60).Sub(c.Latest)
	if want := 60 * time.Second * 10000 / 10001; math.Abs(float64(got-want)) > 100 {
		t.Errorf("a minute of samples at +100 ppm lasts %v, want %v", got, want)
	}
	c.HaveDrift = false
	if got := timesOf(c).at(24_000_001).Sub(c.Latest); got != time.Second+42*time.Nanosecond {
		t.Errorf("a second and a sample is %v", got)
	}
}

// The rack's picture says of every channel at every sample either its level or
// that it was changing thereabouts, and the level is always right.
func TestLaView(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for round := range 300 {
		n := 1 + rng.Intn(3000)
		c := &la.Capture{Config: la.Config{Rate: 1_000_000}, First: 100, Last: 100 + uint64(n), Latest: time.Unix(1000, 0)}
		v := uint16(rng.Intn(4))
		c.Init = v
		vals := []uint16{v}
		density := 1 + rng.Intn(20)
		for i := 1; i < n; i++ {
			// Channel 0 is busy, 1 now and then, 2 never.
			if rng.Intn(density) == 0 {
				v ^= 1
			}
			if rng.Intn(500) == 0 {
				v ^= 2
			}
			if v != vals[i-1] {
				c.Changes = append(c.Changes, la.Change(uint64(100+i)<<16|uint64(v)))
			}
			vals = append(vals, v)
		}
		const limit = 200
		recs := laViewOf(c, timesOf(c), limit)
		if len(recs) > (limit+2)*lvBytes {
			t.Fatalf("round %d: %d records", round, len(recs)/lvBytes)
		}
		exact := len(c.Changes) < limit
		le := binary.LittleEndian
		at := func(k int) int { return int(le.Uint64(recs[k*lvBytes:]) / 1000) }
		k, count := 0, len(recs)/lvBytes
		var busyEver uint16
		for i := range n {
			for k+1 < count && at(k+1) <= i {
				if at(k+1) <= at(k) {
					t.Fatalf("round %d: record %d is not after the one before", round, k+1)
				}
				k++
			}
			bits, busy := le.Uint16(recs[k*lvBytes+lvBits:]), le.Uint16(recs[k*lvBytes+lvBusy:])
			busyEver |= busy
			if (bits^vals[i])&^busy != 0 {
				t.Fatalf("round %d: sample %d is %03b, drawn %03b busy %03b", round, i, vals[i], bits, busy)
			}
		}
		if exact && (busyEver != 0 || count != len(c.Changes)+1) || busyEver&4 != 0 {
			t.Fatalf("round %d: exact %v, busy %03b, %d records of %d changes", round, exact, busyEver, count, len(c.Changes))
		}
	}
}

// A page that has fallen behind is not sent a picture on top (§10.5).
func TestLaViewDropped(t *testing.T) {
	hub := stream.New()
	sub := hub.SubscribeStreams(1<<20, func(string) bool { return true })
	defer sub.Cancel()
	l := &loop{rackHub: hub}
	if l.laShow(&laInst{}, &laView{recs: make([]byte, lvBytes)}) {
		t.Error("a picture was sent into a buffer with no room for it")
	}
}

// What is decoded is recorded a stream a decoder, each record where its first
// edge is, and one that cannot be read at the rate says so and spoils nothing.
func TestLaDecoded(t *testing.T) {
	r := newLaRig(t, "la1=sim:uart:115200:hey+lin:19200:23#0102+can:500k:123#DEADBEEF;18FF1234#R,rate=4M,length=30ms,"+
		"decode=uart:d0:115200+lin:d1:19200+can:d2:500k+uart:d3:2M")
	r.set("capture", "run", runOnce)
	r.until("done", r.taken)
	view := r.in.la.view
	got := r.close()

	edges := map[string]map[int64]bool{"d0": {}, "d1": {}, "d2": {}}
	prev := map[string]any{}
	for _, x := range got["la1.logic"] {
		for d, at := range edges {
			if prev[d] == true && x.v[d] == false {
				at[x.t] = true
			}
			prev[d] = x.v[d]
		}
	}
	total := 0
	for _, tc := range []struct {
		stream string
		check  func(i int, v map[string]any) bool
		least  int
		length float64
	}{
		{"la1.d0.uart", func(i int, v map[string]any) bool {
			return v["value"] == uint64("hey"[i%3]) && v["unsure"] == false
		}, 80, 10 / 115200.0},
		{"la1.d1.lin", func(_ int, v map[string]any) bool {
			return v["id"] == uint64(0x23) && v["len"] == uint64(2) && v["enhanced"] == true && string(v["data"].([]byte)[:2]) == "\x01\x02"
		}, 5, 64 / 19200.0},
		{"la1.d2.can", func(i int, v map[string]any) bool {
			if i%2 == 1 {
				return v["id"] == uint64(0x18ff1234) && v["ext"] == true && v["rtr"] == true && v["len"] == uint64(0)
			}
			return v["id"] == uint64(0x123) && v["ack"] == true && v["dlc"] == uint64(4) && string(v["data"].([]byte)[:4]) == "\xde\xad\xbe\xef"
		}, 100, 0},
	} {
		recs := got[tc.stream]
		total += len(recs)
		if len(recs) < tc.least {
			t.Errorf("%s has %d records", tc.stream, len(recs))
		}
		for i, x := range recs {
			if !tc.check(i, x.v) || x.v["fault"] != uint64(0) {
				t.Errorf("%s record %d: %v", tc.stream, i, x.v)
				break
			}
			if !edges[tc.stream[4:6]][x.t] {
				t.Errorf("%s record %d is not at a falling edge", tc.stream, i)
				break
			}
			if l := x.v["length"].(float64); tc.length > 0 && math.Abs(l-tc.length) > 1e-6 {
				t.Errorf("%s record %d is %v s long, not %v", tc.stream, i, l, tc.length)
				break
			}
		}
	}
	a := got["la1.acq"][0]
	if a.v["decoded"] != uint64(total) || len(got["la1.d3.uart"]) != 0 {
		t.Errorf("%d were decoded, and the account says %v", total, a.v["decoded"])
	}
	if s := view.acq.Params["decoded"]; !strings.Contains(s, "d3.uart not decoded: 4 MS/s is 2 samples a bit") || !strings.HasPrefix(s, "d0.uart ") {
		t.Errorf("the run says %q", s)
	}
	if len(view.notes) != total*lnBytes || !strings.HasPrefix(string(view.notes[lnText:]), "h 68\x00") {
		t.Errorf("%d bytes of notes for %d", len(view.notes), total)
	}
}
