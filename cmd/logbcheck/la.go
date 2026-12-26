package main

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/trukeio/logb"
)

// A logic analyzer's captures are held to their own account of themselves:
// <la>.acq says, once a capture is written, how many changes it has and where
// it lies, and <la>.logic must have just those. Nothing outside the recording
// saw the samples, so this checks what was written and not what was sampled.

// laRun is one capture's changes, as they are in <la>.logic.
type laRun struct {
	n           uint64
	first, last int64 // ns on the recording's axis
	bits        uint64
	fault       string // the first thing wrong with it
}

// laAcq is one record of <la>.acq.
type laAcq struct {
	t           int64
	run         uint32
	event, end  uint64
	changes     uint64
	decoded     uint64  // in all its decoders' streams
	first, last float64 // s, from t
}

const laRecorded = 1 // <la>.acq's event for a capture that is in the recording

func isLogic(s *logb.Schema) bool { return s.Meta["kind"] == "logic" }

func isDecoded(s *logb.Schema) bool { return s.Meta["kind"] == "logic-decoded" }

// readLaDecoded adds a batch of what a decoder read to its run, whose first and
// last are then where the first item begins and the last one ends.
func readLaDecoded(b *logb.Batch, runs map[uint32]*laRun) error {
	r := runs[b.RunID]
	if r == nil {
		r = &laRun{}
		runs[b.RunID] = r
	}
	length := -1
	for f, fd := range b.Schema.Fields {
		if fd.Name == "length" {
			length = f
		}
	}
	if length < 0 {
		return errors.New("it does not say how long what it read is")
	}
	for i := range int(b.Count) {
		ax, err := b.Axis(i)
		if err != nil {
			return err
		}
		v, err := b.Value(i, length)
		if err != nil {
			return err
		}
		secs, _ := v.(float64)
		t := ax.Ticks()
		if r.n == 0 {
			r.first = t
		} else if t < r.last && r.fault == "" {
			r.fault = fmt.Sprintf("item %d begins before the one before it ends", r.n)
		}
		r.last = t + int64(math.Round(secs*1e9))
		r.n++
	}
	return nil
}

// compareDecoded checks what an analyzer's decoders read, by decoder: that it
// is as much as the captures' accounts say, and lies within them.
func compareDecoded(name string, streams map[string]map[uint32]*laRun, acqs []laAcq) (uint64, error) {
	var errs []error
	report := func(format string, a ...any) { errs = append(errs, fmt.Errorf(name+": "+format, a...)) }
	total := uint64(0)
	for _, a := range acqs {
		if a.event != laRecorded {
			continue
		}
		n := uint64(0)
		for _, s := range slices.Sorted(maps.Keys(streams)) {
			r := streams[s][a.run]
			if r == nil {
				continue
			}
			n += r.n
			if r.fault != "" {
				report("run %d, %s: %s", a.run, s, r.fault)
			}
			if float64(r.first-a.t) < a.first*1e9-1 || float64(r.last-a.t) > a.last*1e9+2 {
				report("run %d, %s: something was read outside the capture", a.run, s)
			}
		}
		if n != a.decoded {
			report("run %d has %d decoded items, and its account makes it %d", a.run, n, a.decoded)
		}
		total += n
	}
	return total, errors.Join(errs...)
}

// readLaLogic adds a batch of changes to its run.
func readLaLogic(b *logb.Batch, runs map[uint32]*laRun) error {
	r := runs[b.RunID]
	if r == nil {
		r = &laRun{}
		runs[b.RunID] = r
	}
	if b.Run == nil && r.fault == "" {
		r.fault = "its run is not declared"
	}
	for i := range int(b.Count) {
		ax, err := b.Axis(i)
		if err != nil {
			return err
		}
		t := ax.Ticks()
		var bits uint64
		for f, fd := range b.Schema.Fields {
			if fd.Type != logb.TypeBool {
				continue
			}
			v, err := b.Value(i, f)
			if err != nil {
				return err
			}
			if v == true {
				bits |= 1 << f
			}
		}
		if r.n > 0 && r.fault == "" {
			switch {
			case t <= r.last:
				r.fault = fmt.Sprintf("record %d is not after the one before it", r.n)
			case bits == r.bits:
				r.fault = fmt.Sprintf("record %d changes nothing", r.n)
			}
		}
		if r.n == 0 {
			r.first = t
		}
		r.last, r.bits = t, bits
		r.n++
	}
	return nil
}

func readLaAcq(b *logb.Batch) ([]laAcq, error) {
	var out []laAcq
	for i := range int(b.Count) {
		ax, err := b.Axis(i)
		if err != nil {
			return nil, err
		}
		a := laAcq{t: ax.Ticks()}
		have := 0
		for f, fd := range b.Schema.Fields {
			v, err := b.Value(i, f)
			if errors.Is(err, logb.ErrFieldAbsent) {
				continue
			}
			if err != nil {
				return nil, err
			}
			u, _ := v.(uint64)
			x, _ := v.(float64)
			switch fd.Name {
			case "run":
				a.run = uint32(u)
			case "event":
				a.event = u
			case "end":
				a.end = u
			case "changes":
				a.changes = u
			case "decoded":
				a.decoded = u
				continue // recordings from before there were decoders have none
			case "first":
				a.first = x
			case "last":
				a.last = x
			default:
				continue
			}
			have++
		}
		if have != 6 {
			return nil, errors.New("it lacks a field a capture's account has")
		}
		out = append(out, a)
	}
	return out, nil
}

// compareLa checks one analyzer's captures and returns how many there are.
func compareLa(name string, runs map[uint32]*laRun, acqs []laAcq) (int, error) {
	var errs []error
	report := func(format string, a ...any) { errs = append(errs, fmt.Errorf(name+": "+format, a...)) }
	seen := map[uint32]bool{}
	n := 0
	for _, a := range acqs {
		if a.event != laRecorded {
			if a.run != 0 {
				report("run %d has an account that says nothing was kept", a.run)
			}
			continue
		}
		n++
		if seen[a.run] {
			report("run %d has two accounts", a.run)
			continue
		}
		seen[a.run] = true
		r := runs[a.run]
		if r == nil {
			report("run %d has an account and no records", a.run)
			continue
		}
		if r.fault != "" {
			report("run %d: %s", a.run, r.fault)
		}
		if r.n != a.changes+1 {
			report("run %d has %d records, and its account makes it %d", a.run, r.n, a.changes+1)
		}
		// The account's offsets are doubles of whole nanoseconds.
		if d := float64(r.first-a.t) - a.first*1e9; math.Abs(d) > 1 {
			report("run %d begins %.0f ns from where its account puts it", a.run, d)
		}
		if float64(r.last-a.t) >= a.last*1e9+1 {
			report("run %d has a change after its end", a.run)
		}
	}
	var open []uint32
	for id := range runs {
		if !seen[id] {
			open = append(open, id)
		}
	}
	slices.Sort(open)
	// The account comes last, so the capture being written when the daemon
	// stopped has none; there can be only one, and it is the last.
	for i, id := range open {
		last := true
		for other := range runs {
			last = last && other <= id
		}
		if i > 0 || !last {
			report("run %d has records and no account", id)
		}
	}
	return n, errors.Join(errs...)
}
