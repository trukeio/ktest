package la

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
)

// vcdUnit is the unit a dump's times are in, and how many there are to a
// second: the coarsest a sample is a whole number of, or else a nanosecond, to
// which times are rounded. sigrok takes the unit for its sample rate and fills
// in every sample between, so a finer one than need be makes a file that it
// and PulseView take for ever to open.
func (c Config) vcdUnit() (string, uint64) {
	for _, u := range []struct {
		name string
		n    uint64
	}{{"10 us", 100_000}, {"1 us", 1_000_000}, {"100 ns", 10_000_000}, {"10 ns", 100_000_000}} {
		if u.n%c.Rate == 0 {
			return u.name, u.n
		}
	}
	return "1 ns", 1_000_000_000
}

// WriteVCD writes the capture as a Value Change Dump, which PulseView, GTKWave
// and Surfer open. Time 0 is the first sample held. names are the channels'
// names, from 0; a channel without one is D0, D1 and so on.
func (c *Capture) WriteVCD(w io.Writer, names []string) error {
	unit, perSecond := c.vcdUnit()
	b := bufio.NewWriterSize(w, 1<<16)
	n := c.Channels()
	fmt.Fprintf(b, "$comment %s, %d channels, %s", FormatRate(c.Rate), n, c.End)
	if c.Triggered {
		fmt.Fprintf(b, ", trigger at %d x %s", scale(c.Trigger-c.First, perSecond, c.Rate), unit)
	}
	fmt.Fprintf(b, " $end\n$timescale %s $end\n$scope module la $end\n", unit)
	for ch := range n {
		name := "D" + strconv.Itoa(ch)
		if ch < len(names) && names[ch] != "" {
			name = names[ch]
		}
		fmt.Fprintf(b, "$var wire 1 %c %s $end\n", '!'+ch, name)
	}
	fmt.Fprintf(b, "$upscope $end\n$enddefinitions $end\n")

	put := func(v, which uint16) {
		for ch := range n {
			if which>>ch&1 == 1 {
				b.Write([]byte{'0' + byte(v>>ch&1), byte('!' + ch), '\n'})
			}
		}
	}
	fmt.Fprintf(b, "#0\n")
	put(c.Init, 0xffff)
	prev := c.Init
	var num []byte
	for _, ch := range c.Changes {
		num = strconv.AppendUint(append(num[:0], '#'), scale(ch.At()-c.First, perSecond, c.Rate), 10)
		b.Write(append(num, '\n'))
		put(ch.Bits(), ch.Bits()^prev)
		prev = ch.Bits()
	}
	// The end is a time of its own, so that a quiet tail keeps its length.
	fmt.Fprintf(b, "#%d\n", scale(c.Len(), perSecond, c.Rate))
	return b.Flush()
}
