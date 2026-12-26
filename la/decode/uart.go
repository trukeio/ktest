package decode

// A char is one asynchronous character as it was read.
type char struct {
	value uint32
	stop  bool // its stop bits were high
	even  bool // the ones in it and its parity bit are even in number
	zero  bool // it was low throughout
}

// char reads a character whose start bit falls at s. ok is false if the
// capture ends first.
func (l *line) char(s, spb float64, bits, parity, stop int) (c char, ok bool) {
	n := 1 + bits + parity + stop
	if s+(float64(n)-0.5)*spb >= l.last {
		return c, false
	}
	bit := func(k int) bool { return l.high(s + (float64(k)+0.5)*spb) }
	c.stop, c.even, c.zero = true, true, true
	for k := range bits + parity {
		if bit(1 + k) {
			c.even = !c.even
			c.zero = false
			if k < bits {
				c.value |= 1 << k
			}
		}
	}
	for k := range stop {
		if bit(1 + bits + parity + k) {
			c.zero = false
		} else {
			c.stop = false
		}
	}
	return c, true
}

func (d Decoder) uart(l *line) []Item {
	spb := l.rate / float64(d.Rate)
	parity := 0
	if d.Parity != 'N' {
		parity = 1
	}
	n := float64(1 + d.Bits + parity + d.Stop)
	var items []Item
	sure := false
	for i := l.falling(0); i < len(l.edges); {
		s := l.edges[i]
		// Within a character the line is high for a bit less than it is long.
		if s-l.since(i) >= (n-0.5)*spb {
			sure = true
		}
		if l.high(s + spb/2) { // a spike, not a start bit
			i = l.falling(i + 1)
			continue
		}
		c, ok := l.char(s, spb, d.Bits, parity, d.Stop)
		if !ok {
			break
		}
		it := Item{From: sample(s), To: sample(s + n*spb), Value: c.value}
		if !sure {
			it.Flags |= Unsure
		}
		next := s + (n-0.5)*spb
		switch {
		case c.zero:
			it.Fault = Break
			it.To = sample(min(l.edge(i+1), l.last))
			next = l.edge(i + 1)
			sure = true // what comes after it starts with a start bit
		case !c.stop:
			it.Fault = Framing
			// The line must be seen high before it can fall again.
			sure = false
		case parity == 1 && c.even != (d.Parity == 'E'):
			it.Fault = Parity
		}
		items = append(items, it)
		if next >= l.last {
			break
		}
		i = l.falling(l.after(next))
	}
	return items
}
