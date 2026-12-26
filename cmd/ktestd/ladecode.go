//go:build linux

package main

import (
	"encoding/binary"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/trukeio/logb"

	"github.com/trukeio/ktest/can"
	"github.com/trukeio/ktest/la"
	ladecode "github.com/trukeio/ktest/la/decode"
	"github.com/trukeio/ktest/record"
)

// What is decoded from a capture goes two ways. The recording gets a stream a
// decoder, <la>.d<N>.uart and so on, with a field for each thing there is to
// know. The rack gets <la>.notes: a stretch of an input and a few words to
// write on it, which is all a page needs and is the same for every protocol.

// laNotesMax is how many notes the rack is sent of a capture; the page says
// when there were more. The recording has them all.
const laNotesMax = 10_000

// The layout of a decoded record: t 0-7, length 8-15, value 16-19, flags 20,
// fault 21, bytes 22, dlc 23, then the data, of which each protocol has as much
// as it may need.
const (
	ldLength = 8
	ldValue  = 16
	ldFlags  = 20
	ldFault  = 21
	ldLen    = 22
	ldDLC    = 23
	ldData   = 24
)

func laDecodedBytes(protocol string) int {
	switch protocol {
	case ladecode.LIN:
		return ldData + 8
	case ladecode.CAN:
		return ldData + can.MaxLen
	}
	return ldData
}

// laDecodedSchema is what one decoder read, <la>.d<N>.<protocol>.
func laDecodedSchema(name string, d ladecode.Decoder) *logb.Schema {
	var faults []string
	for f := ladecode.Framing; f <= ladecode.NoRate; f++ {
		faults = append(faults, fmt.Sprintf("%d %v", f, f))
	}
	flag := func(name string, mask uint32, desc string) logb.Field {
		n := uint32(0)
		for mask>>n&1 == 0 {
			n++
		}
		return bit(name, ldFlags, n, desc)
	}
	size := laDecodedBytes(d.Protocol)
	fs := []logb.Field{
		f64("length", ldLength, "s", "how long it took, from its first edge, which is this record's time"),
		u8("fault", ldFault, "what was wrong with it: 0 nothing, "+strings.Join(faults, ", ")),
	}
	data := func(desc string) {
		fs = append(fs, u8("len", ldLen, "how many of the data bytes there were"),
			logb.Field{Name: "data", BitOffset: 8 * ldData, BitWidth: uint32(8 * (size - ldData)), Type: logb.TypeBytes, Desc: desc})
	}
	switch d.Protocol {
	case ladecode.UART:
		fs = append(fs, u32("value", ldValue, "the character"),
			flag("unsure", ladecode.Unsure, "the line had not been idle since the capture began, so this may not be where a character starts"))
	case ladecode.LIN:
		fs = append(fs, u32("id", ldValue, "the identifier, without its parity"),
			flag("no_response", ladecode.NoResponse, "a header nobody answered"),
			flag("enhanced", ladecode.Enhanced, "the checksum takes in the identifier"))
		data("the response without its checksum")
	case ladecode.CAN:
		fs = append(fs, u32("id", ldValue, "the identifier; 0 if the fault came before its end"),
			flag("ext", ladecode.Extended, "the identifier has 29 bits"),
			flag("rtr", ladecode.Remote, "a remote frame"),
			flag("fd", ladecode.FD, "a CAN FD frame"),
			flag("brs", ladecode.BRS, "its data went at the data rate"),
			flag("esi", ladecode.ESI, "its sender was error passive"),
			flag("ack", ladecode.Acked, "a node acknowledged it"),
			u8("dlc", ldDLC, "the data length code"))
		data("the data, up to where a fault began")
	}
	return record.Schema(name+"."+d.Name(), uint32(8*size), fs, map[string]string{
		"instrument": name,
		"kind":       "logic-decoded",
		"decoder":    d.String(),
		"source":     "read by ktestd from the changes of the same run in " + name + ".logic",
		"clock":      "that of " + name + ".logic",
	})
}

// The note layout: t 0-7, length 8-15 in ns, input 16, flags 17 (fault bit 0,
// unsure bit 1), text.
const (
	lnLength  = 8
	lnInput   = 16
	lnFlags   = 17
	lnText    = 24
	lnTextLen = 72
	lnBytes   = lnText + lnTextLen
)

func laNotesSchema(name string) *logb.Schema {
	return record.Schema(name+".notes", 8*lnBytes, []logb.Field{
		{Name: "length", BitOffset: 8 * lnLength, BitWidth: 64, Type: logb.TypeUint, Unit: "ns", Desc: "how long the stretch is"},
		u8("input", lnInput, "the input it is on"),
		bit("fault", lnFlags, 0, "it could not be read, or was wrong"),
		bit("unsure", lnFlags, 1, "it may not be where a character starts"),
		str("text", lnText, lnTextLen, "what was read, the most telling word first"),
	}, map[string]string{
		"instrument": name,
		"kind":       "logic-notes",
		"of":         name,
		"source":     "what was decoded from a capture, for its picture, which follows",
	})
}

// laDecoded is what all the decoders made of a capture.
type laDecoded struct {
	recs    [][]byte // by decoder
	notes   []byte
	total   uint32
	summary string
}

func laDecode(c *la.Capture, ts laTimes, decoders []ladecode.Decoder) laDecoded {
	var out laDecoded
	base := ts.at(c.First)
	left := laNotesMax
	var said []string
	for _, d := range decoders {
		if err := d.Check(c.Config); err != nil {
			out.recs = append(out.recs, nil)
			said = append(said, d.Name()+" not decoded: "+strings.TrimPrefix(err.Error(), "decode: "))
			continue
		}
		items := d.Decode(c)
		out.total += uint32(len(items))
		size := laDecodedBytes(d.Protocol)
		recs := make([]byte, size*len(items))
		faults := 0
		for k, i := range items {
			from, to := ts.at(i.From).Sub(base), ts.at(i.To).Sub(base)
			rec := recs[k*size : (k+1)*size]
			record.PutTime(rec, from)
			binary.LittleEndian.PutUint64(rec[ldLength:], math.Float64bits((to - from).Seconds()))
			binary.LittleEndian.PutUint32(rec[ldValue:], i.Value)
			rec[ldFlags], rec[ldFault], rec[ldLen], rec[ldDLC] = i.Flags, uint8(i.Fault), uint8(len(i.Data)), i.DLC
			copy(rec[ldData:], i.Data)
			if i.Fault != ladecode.None {
				faults++
			}
			if left > 0 {
				left--
				out.notes = addNote(out.notes, d, i, from, to-from)
			}
		}
		out.recs = append(out.recs, recs)
		s := fmt.Sprintf("%s %d %s", d.Name(), len(items), d.Noun())
		if faults > 0 {
			s += fmt.Sprintf(", %d with a fault", faults)
		}
		said = append(said, s)
	}
	out.summary = strings.Join(said, "; ")
	return out
}

func addNote(notes []byte, d ladecode.Decoder, i ladecode.Item, from, length time.Duration) []byte {
	n := len(notes)
	notes = append(notes, make([]byte, lnBytes)...)
	rec := notes[n:]
	record.PutTime(rec, from)
	binary.LittleEndian.PutUint64(rec[lnLength:], uint64(length))
	rec[lnInput] = uint8(d.Input)
	if i.Fault != ladecode.None {
		rec[lnFlags] |= 1
	}
	if d.Protocol == ladecode.UART && i.Flags&ladecode.Unsure != 0 {
		rec[lnFlags] |= 2
	}
	text := d.Text(i)
	if len(text) > lnTextLen {
		text = text[:lnTextLen-len("…")] + "…" // all of it ASCII up to here
	}
	copy(rec[lnText:], text)
	return notes
}

// parseDecoders reads the decode= of a -la flag, decoders joined by +.
func parseDecoders(s string, channels int) ([]ladecode.Decoder, error) {
	var out []ladecode.Decoder
	for _, one := range strings.Split(s, "+") {
		d, err := ladecode.Parse(one)
		if err != nil {
			return nil, err
		}
		if d.Input >= channels {
			return nil, fmt.Errorf("there is no input d%d among %d", d.Input, channels)
		}
		for _, x := range out {
			if x.Name() == d.Name() {
				return nil, fmt.Errorf("%s is asked for twice", d.Name())
			}
		}
		out = append(out, d)
	}
	return out, nil
}

func decoderSpecs(ds []ladecode.Decoder) string {
	var s []string
	for _, d := range ds {
		s = append(s, d.String())
	}
	return strings.Join(s, " ")
}

func (x laDecoded) params(p map[string]string) {
	if x.summary != "" {
		p["decoded"] = x.summary
		p["notes"] = strconv.FormatUint(uint64(x.total), 10)
	}
}
