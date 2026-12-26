// Package decode reads serial buses out of a logic analyzer's capture: UART,
// LIN and CAN, classic and FD.
//
// A decoder is told the bit rate; it does not guess one. What it cannot read it
// says so of, as an Item with a Fault, rather than leaving a gap: a line at
// another rate shows as faults, not as silence. What the capture's end cuts
// short is left out, because nothing is known to be wrong with it.
package decode

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/trukeio/ktest/la"
)

// The protocols.
const (
	UART = "uart"
	LIN  = "lin"
	CAN  = "can"
)

// MinSamples is the fewest samples a bit that are decoded. With fewer, the
// place of an edge is not known well enough to say which bit it belongs to.
const MinSamples = 4

// A Decoder reads one input as one protocol.
type Decoder struct {
	Protocol string
	Input    int
	Rate     uint64 // bits a second

	// DataRate is the rate of a CAN FD frame's data phase; 0 if not known, and
	// then a frame that switches to it is a fault.
	DataRate uint64

	// A UART character: 5 to 9 bits, parity N, E or O, and 1 or 2 stop bits.
	Bits   int
	Parity byte
	Stop   int
}

// Parse reads a decoder: uart:d0:115200, uart:d0:9600:8E1, lin:d1:19200,
// can:d2:500k or can:d2:500k/2M.
func Parse(s string) (Decoder, error) {
	bad := func(why string) (Decoder, error) {
		return Decoder{}, fmt.Errorf("decode: %q: %s; want uart:d0:115200, uart:d0:9600:8E1, lin:d1:19200, can:d2:500k or can:d2:500k/2M", s, why)
	}
	p := strings.Split(s, ":")
	if len(p) < 3 {
		return bad("it lacks a part")
	}
	d := Decoder{Protocol: p[0]}
	n, err := strconv.Atoi(strings.TrimPrefix(p[1], "d"))
	if err != nil || p[1] != "d"+strconv.Itoa(n) || n < 0 || n > 15 {
		return bad("the input is d0 to d15")
	}
	d.Input = n
	rate, data, fd := strings.Cut(p[2], "/")
	if d.Rate, err = la.ParseRate(rate); err != nil || d.Rate == 0 {
		return bad("the bit rate is not one")
	}
	if fd {
		if d.DataRate, err = la.ParseRate(data); err != nil || d.DataRate < d.Rate {
			return bad("the data rate is not one, or is below the other")
		}
	}
	form := ""
	switch {
	case len(p) == 4 && p[0] == UART:
		form = p[3]
	case len(p) > 3:
		return bad("it has a part too many")
	}
	switch d.Protocol {
	case UART:
		if form == "" {
			form = "8N1"
		}
		if len(form) != 3 || form[0] < '5' || form[0] > '9' || !strings.Contains("NEO", form[1:2]) || form[2] < '1' || form[2] > '2' {
			return bad("a character is 8N1, 7E2 and the like")
		}
		d.Bits, d.Parity, d.Stop = int(form[0]-'0'), form[1], int(form[2]-'0')
	case LIN, CAN:
	default:
		return bad("no such protocol")
	}
	if fd && d.Protocol != CAN {
		return bad("only CAN has a data rate")
	}
	return d, nil
}

// Name is the input and the protocol, d0.uart, which is what the daemon calls
// the stream of what was decoded.
func (d Decoder) Name() string { return fmt.Sprintf("d%d.%s", d.Input, d.Protocol) }

// String is the decoder as Parse reads it.
func (d Decoder) String() string {
	s := fmt.Sprintf("%s:d%d:%d", d.Protocol, d.Input, d.Rate)
	if d.DataRate != 0 {
		s += fmt.Sprintf("/%d", d.DataRate)
	}
	if d.Protocol == UART {
		s += fmt.Sprintf(":%d%c%d", d.Bits, d.Parity, d.Stop)
	}
	return s
}

// Check says whether a capture taken so can be decoded.
func (d Decoder) Check(c la.Config) error {
	if d.Input >= c.Channels() {
		return fmt.Errorf("decode: there is no input d%d among %d", d.Input, c.Channels())
	}
	if fast := max(d.Rate, d.DataRate); c.Rate < MinSamples*fast {
		return fmt.Errorf("decode: %s is %.3g samples a bit, and it takes %d",
			la.FormatRate(c.Rate), float64(c.Rate)/float64(fast), MinSamples)
	}
	return nil
}

// Decode reads a capture that passes Check. The items are in order and do not
// overlap.
func (d Decoder) Decode(c *la.Capture) []Item {
	l := lineOf(c, d.Input)
	var items []Item
	switch d.Protocol {
	case UART:
		items = d.uart(l)
	case LIN:
		items = d.lin(l)
	case CAN:
		items = d.can(l)
	}
	// A sender's clock is not the one the length was worked out with, so what
	// follows at once may begin a little before the end of what it follows.
	for i := range items {
		items[i].To = min(items[i].To, c.Last)
		if i > 0 {
			items[i-1].To = min(items[i-1].To, items[i].From)
		}
	}
	return items
}

// A Fault is what is wrong with an item.
type Fault uint8

const (
	None       Fault = iota
	Framing          // UART, LIN: a character's stop bit was low
	Parity           // UART: a character's parity; LIN: the identifier's
	Break            // UART: low for a character and longer; often meant
	Sync             // LIN: no sync byte at the rate after a break
	Checksum         // LIN
	Short            // LIN: a response of one byte, which has no room for a checksum
	Stuff            // CAN: six bits alike with nothing driving the bus dominant
	ErrorFrame       // CAN: six dominant bits, by which a node says it saw an error
	CRC              // CAN
	Form             // CAN: a bit that is always the same was not
	NoRate           // CAN: it switched to a data rate the decoder was not given
)

func (f Fault) String() string {
	return [...]string{"", "framing error", "parity error", "break", "no sync", "checksum error", "one byte response",
		"stuff error", "error frame", "CRC error", "form error", "data rate not given"}[f]
}

// Flags of an item.
const (
	Extended = 1 << iota // CAN: a 29-bit identifier
	Remote               // CAN: a remote frame
	FD                   // CAN: an FD frame
	BRS                  // CAN: its data went at the data rate
	ESI                  // CAN: its sender was error passive
	Acked                // CAN: a node acknowledged it
)

const (
	Unsure     = 1 << iota // UART: the line had not been idle for a character yet, so this may be the middle of one
	NoResponse             // LIN: a header nobody answered
	Enhanced               // LIN: the checksum takes in the identifier
)

// An Item is a character, a LIN frame or a CAN frame.
type Item struct {
	From, To uint64 // the samples it takes, From the first and To one past the last
	Value    uint32 // the character, or the identifier
	Flags    uint8
	Fault    Fault
	HaveID   bool   // LIN, CAN: it got as far as an identifier
	DLC      uint8  // CAN
	Data     []byte // LIN, CAN
}

// Text says what an item is, the most telling word first.
func (d Decoder) Text(i Item) string {
	var w []string
	add := func(format string, a ...any) { w = append(w, fmt.Sprintf(format, a...)) }
	switch d.Protocol {
	case UART:
		switch {
		case i.Fault == Break:
		case i.Value == ' ':
			add("SP 20")
		case i.Value > ' ' && i.Value < 0x7f:
			add("%c %02X", rune(i.Value), i.Value)
		default:
			add("%02X", i.Value)
		}
	case LIN:
		if i.HaveID {
			add("%02X", i.Value)
			switch {
			case i.Flags&NoResponse != 0 && i.Fault == None:
				add("no response")
			case len(i.Data) > 0:
				add("[%d] % X", len(i.Data), i.Data)
			}
		}
	case CAN:
		if i.HaveID {
			if i.Flags&Extended != 0 {
				add("%08X", i.Value)
			} else {
				add("%03X", i.Value)
			}
			if i.Flags&FD != 0 {
				add("FD")
			}
			if i.Flags&Remote != 0 {
				add("remote")
			}
			if len(i.Data) > 0 || i.Fault == None {
				add("[%d]", len(i.Data))
			}
			if len(i.Data) > 0 {
				add("% X", i.Data)
			}
			if i.Fault == None && i.Flags&Acked == 0 {
				add("not acknowledged")
			}
		}
	}
	if i.Fault != None {
		add("%s", i.Fault)
	}
	return strings.Join(w, " ")
}

// Noun is what the decoder's items are called.
func (d Decoder) Noun() string {
	if d.Protocol == UART {
		return "characters"
	}
	return "frames"
}

// A line is one input's edges. Places on it are in samples, and an edge lies
// half a sample before the first sample that shows it.
type line struct {
	rate        float64
	first, last float64
	init        bool
	edges       []float64
	at          int // a place in edges near the last one asked about
}

func lineOf(c *la.Capture, ch int) *line {
	l := &line{rate: float64(c.Rate), first: float64(c.First) - 0.5, last: float64(c.Last) - 0.5, init: c.Init>>ch&1 == 1}
	prev := l.init
	for _, x := range c.Changes {
		if v := x.Bits()>>ch&1 == 1; v != prev {
			l.edges = append(l.edges, float64(x.At())-0.5)
			prev = v
		}
	}
	return l
}

// after is the index of the first edge after x.
func (l *line) after(x float64) int {
	// Nearly always within a few edges of the last.
	i := l.at
	for n := 0; n < 16; n++ {
		switch {
		case i > 0 && l.edges[i-1] > x:
			i--
		case i < len(l.edges) && l.edges[i] <= x:
			i++
		default:
			l.at = i
			return i
		}
	}
	l.at = sort.Search(len(l.edges), func(k int) bool { return l.edges[k] > x })
	return l.at
}

// high is the level at x.
func (l *line) high(x float64) bool { return l.level(l.after(x)) }

// level is the level before edge i.
func (l *line) level(i int) bool { return l.init == (i%2 == 0) }

// falling is the index of the first falling edge from edge i on, or the number
// of edges if there is none.
func (l *line) falling(i int) int {
	if !l.level(i) {
		i++
	}
	return min(i, len(l.edges))
}

// edge is where edge i is, or +Inf if there are not so many.
func (l *line) edge(i int) float64 {
	if i < len(l.edges) {
		return l.edges[i]
	}
	return math.Inf(1)
}

// since is where the level before edge i began, as far as the capture knows.
func (l *line) since(i int) float64 {
	if i == 0 {
		return l.first
	}
	return l.edges[i-1]
}

// sample is the first sample at or after x.
func sample(x float64) uint64 { return uint64(math.Max(0, math.Ceil(x))) }
