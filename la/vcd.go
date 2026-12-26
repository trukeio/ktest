package la

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
)

// WriteVCD writes the capture as a Value Change Dump, which PulseView, GTKWave
// and Surfer open. Time 0 is the first sample held. names are the channels'
// names, from 0; a channel without one is D0, D1 and so on.
func (c *Capture) WriteVCD(w io.Writer, names []string) error {
	const ps = 1_000_000_000_000 // 24 MS/s is not a whole number of ns
	b := bufio.NewWriterSize(w, 1<<16)
	n := c.Channels()
	fmt.Fprintf(b, "$comment %s, %d channels, %s", FormatRate(c.Rate), n, c.End)
	if c.Triggered {
		fmt.Fprintf(b, ", trigger at %d ps", scale(c.Trigger-c.First, ps, c.Rate))
	}
	fmt.Fprintf(b, " $end\n$timescale 1 ps $end\n$scope module la $end\n")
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
		num = strconv.AppendUint(append(num[:0], '#'), scale(ch.At()-c.First, ps, c.Rate), 10)
		b.Write(append(num, '\n'))
		put(ch.Bits(), ch.Bits()^prev)
		prev = ch.Bits()
	}
	// The end is a time of its own, so that a quiet tail keeps its length.
	fmt.Fprintf(b, "#%d\n", scale(c.Len(), ps, c.Rate))
	return b.Flush()
}
