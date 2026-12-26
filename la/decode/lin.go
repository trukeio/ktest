package decode

import "math"

// A break is thirteen bits low or more, and a slave takes eleven for one. No
// character is low for more than nine.
const linBreak = 10.5

func (d Decoder) lin(l *line) []Item {
	var items []Item
	nominal := l.rate / float64(d.Rate)
	isBreak := func(i int) bool { return min(l.edge(i+1), l.last)-l.edge(i) >= linBreak*nominal }
	for i := l.falling(0); i < len(l.edges); {
		if !isBreak(i) {
			i += 2
			continue
		}
		it, next, ok := d.linFrame(l, i, nominal, isBreak)
		if !ok {
			break
		}
		items = append(items, it)
		i = next
	}
	return items
}

// linFrame reads the frame whose break falls at edge i, and is where to look
// for the next. ok is false if the capture ends in it.
func (d Decoder) linFrame(l *line, i int, spb float64, isBreak func(int) bool) (it Item, next int, ok bool) {
	it.From = sample(l.edges[i])
	next = i + 2
	// The sync byte is 0x55, whose ten edges are a bit apart, and measure the
	// master's rate.
	s := l.edge(next)
	if next+9 >= len(l.edges) {
		// The capture may end here, or the line be quiet for good.
		if from := l.edge(i + 1); from < l.last && l.last-max(from, l.edge(len(l.edges)-1)) > 14*spb {
			it.To, it.Fault = sample(min(l.edge(i+1), l.last)), Sync
			return it, next, true
		}
		return it, next, false
	}
	bit := (l.edges[next+8] - s) / 8
	good := math.Abs(bit/spb-1) < 0.15
	for k := range 10 {
		good = good && math.Abs(l.edges[next+k]-(s+float64(k)*bit)) < 0.4*bit
	}
	if !good {
		it.To, it.Fault = sample(l.edge(i+1)), Sync
		return it, next, true
	}
	spb = bit

	// Then the identifier, and up to nine characters more, until a break.
	end := s + 10*spb
	fault := None
	var got []byte
	from := l.falling(l.after(s + 9.5*spb))
	cut := false
	for len(got) < 10 && from < len(l.edges) && !isBreak(from) {
		if from == len(l.edges)-1 {
			// Low to the capture's end: a character, or a break not yet long
			// enough to be one.
			cut = true
			break
		}
		at := l.edges[from]
		if l.high(at + spb/2) {
			from = l.falling(from + 1)
			continue
		}
		c, whole := l.char(at, spb, 8, 0, 1)
		if !whole {
			cut = true
			break
		}
		if !c.stop && fault == None {
			fault = Framing
		}
		got = append(got, byte(c.value))
		end = at + 10*spb
		from = l.falling(l.after(at + 9.5*spb))
	}
	next = from
	it.To = sample(end)
	// Without a break after it, a frame is known to be whole if its checksum
	// is, or if nothing follows for longer than a response takes to begin.
	open := cut || from >= len(l.edges) && l.last-end < 14*spb
	if len(got) == 0 {
		if open {
			return it, next, false
		}
		it.Fault = Sync
		return it, next, true
	}
	pid := got[0]
	it.Value, it.HaveID, it.Fault = uint32(pid&0x3f), true, fault
	b := func(n int) byte { return pid >> n & 1 }
	parity := b(6) == b(0)^b(1)^b(2)^b(4) && b(7) == 1^b(1)^b(3)^b(4)^b(5)
	good = false
	switch n := len(got); n {
	case 1:
		it.Flags |= NoResponse
	case 2:
		if it.Fault == None {
			it.Fault = Short
		}
	default:
		it.Data = got[1 : n-1]
		sum := got[n-1]
		classic, enhanced := linSum(0, it.Data), linSum(pid, it.Data)
		switch id := it.Value; {
		case sum == enhanced && id < 60:
			it.Flags |= Enhanced
			good = true
		case sum == classic:
			good = true
		case it.Fault == None:
			it.Fault = Checksum
		}
	}
	if !parity && it.Fault == None {
		it.Fault = Parity
	}
	return it, next, good || !open
}

// linSum is the inverted sum with carries of the data, begun with the
// identifier for the enhanced kind and with 0 for the classic.
func linSum(sum byte, data []byte) byte {
	n := uint(sum)
	for _, b := range data {
		if n += uint(b); n > 255 {
			n -= 255
		}
	}
	return ^byte(n)
}
