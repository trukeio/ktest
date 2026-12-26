//go:build linux

package main

import (
	"encoding/binary"
	"strconv"
	"strings"
	"time"

	"github.com/trukeio/logb"

	"github.com/trukeio/ktest/la"
	ladecode "github.com/trukeio/ktest/la/decode"
	"github.com/trukeio/ktest/record"
)

// The rack's picture of a capture, <la>.view: its changes, up to laViewMax of
// them, and in the rack's stream alone. The recording has every change, in
// <la>.logic.
//
// It is not a scope's envelope, one bucket a pixel column, because what is
// looked for in a capture is a byte in a millisecond of a second, and a page
// must be able to zoom in to it. So the edges themselves go, as they are, for
// any capture with no more than that. In a busier one, each stretch with more
// than one change in it is reduced to where it begins and ends and which
// channels changed on the way: a page draws those as busy, and never an edge
// where there was none or a level that was not held.

const laViewMax = 64 << 10

// The view record layout: t 0-7, bits 8-9, busy 10-11.
const (
	lvBits  = 8
	lvBusy  = 10
	lvBytes = 12
)

func laViewSchema(name string, channels int, names []string, decoders []ladecode.Decoder) *logb.Schema {
	u16 := func(name string, at uint32, desc string) logb.Field {
		return logb.Field{Name: name, BitOffset: 8 * at, BitWidth: 16, Type: logb.TypeUint, Desc: desc}
	}
	return record.Schema(name+".view", 8*lvBytes, []logb.Field{
		u16("bits", lvBits, "the inputs from here to the next record, input 0 in bit 0"),
		u16("busy", lvBusy, "the inputs that changed between here and the next record, whose bits then say nothing"),
	}, map[string]string{
		"instrument": name,
		"kind":       "logic-view",
		"of":         name,
		"channels":   strconv.Itoa(channels),
		"names":      strings.Join(names, " "),
		"decoders":   decoderSpecs(decoders),
		"source":     "the changes of a capture, or where there were too many, the stretches they fell in",
	})
}

// laView is a capture's picture, kept to be shown again to a page that joins
// after it was taken.
type laView struct {
	acq  *record.Acq
	t    time.Time // the capture's reference: its trigger, or its first sample
	base time.Time // what the records' times count from
	recs []byte
	// notes are what was decoded from it, in the stream before it, so that a
	// page has them when it draws it.
	notes []byte
}

// laViewOf reduces a capture to no more than about limit records.
func laViewOf(c *la.Capture, ts laTimes, limit int) []byte {
	base := ts.at(c.First)
	recs := make([]byte, 0, min(limit+2, len(c.Changes)+1)*lvBytes)
	add := func(i uint64, bits, busy uint16) {
		n := len(recs)
		recs = append(recs, make([]byte, lvBytes)...)
		record.PutTime(recs[n:], ts.at(i).Sub(base))
		binary.LittleEndian.PutUint16(recs[n+lvBits:], bits)
		binary.LittleEndian.PutUint16(recs[n+lvBusy:], busy)
	}
	add(c.First, c.Init, 0)
	if len(c.Changes) < limit {
		for _, x := range c.Changes {
			add(x.At(), x.Bits(), 0)
		}
		return recs
	}
	// Two records at most to a stretch, so half as many stretches.
	n := uint64(limit / 2)
	width := (c.Len() + n - 1) / n
	prev := c.Init
	for i := 0; i < len(c.Changes); {
		first := c.Changes[i]
		end := c.First + ((first.At()-c.First)/width+1)*width
		last, busy := first, uint16(0)
		prev = first.Bits()
		for i++; i < len(c.Changes) && c.Changes[i].At() < end; i++ {
			last = c.Changes[i]
			busy |= last.Bits() ^ prev
			prev = last.Bits()
		}
		add(first.At(), first.Bits(), busy)
		if last != first {
			add(last.At(), last.Bits(), 0)
		}
	}
	return recs
}

// laShow puts a capture's picture in the rack's stream, if there is room for it
// (§10.5), and says whether there was.
func (l *loop) laShow(a *laInst, v *laView) bool {
	const margin = 1 << 20
	if l.rackHub != nil && l.rackHub.Room() < len(v.recs)+len(v.notes)+margin {
		return false
	}
	if err := l.w.ShowBatches(v.t, v.acq, v.base, rackBatch{a.notes, v.notes}, rackBatch{a.viewStream, v.recs}); err != nil {
		fatalf("write: %v", err)
	}
	return true
}

// welcome brings a page that has just joined the rack's stream up to date: with
// the settings and states in force, which on a quiet rack nothing else would
// restate, and with the last capture of each analyzer, since one taken on
// request may not be followed by another for hours. Pages that were there
// already get it all again, and know a capture by its run.
func (l *loop) welcome(now time.Time) {
	if l.rackHub == nil {
		return
	}
	joined := l.rackHub.Stats().Joined
	if joined == l.rackJoined {
		return
	}
	if err := l.w.RestateRack(now); err != nil {
		fatalf("write: %v", err)
	}
	for _, in := range l.insts {
		if in.la != nil && in.la.view != nil && !l.laShow(in.la, in.la.view) {
			return // tried again at the next tick
		}
	}
	l.rackJoined = joined
}
