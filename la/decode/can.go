package decode

import (
	"math"
	"math/bits"
)

// Where in a bit it is read, and where a node of the bus is taken to switch
// between the two rates of an FD frame, which it does at its sample point.
// Nodes differ in that; see canReader.faster.
const (
	canSample     = 0.7
	canNodeSample = 0.8
)

// canIdle is the recessive bits before a start of frame. Between two frames
// there are ten at the least, and within one never more than six.
const canIdle = 9.5

func (d Decoder) can(l *line) []Item {
	var items []Item
	spb := l.rate / float64(d.Rate)
	idle := func(i int) bool { return l.edge(i)-l.since(i) >= canIdle*spb }
	for i := l.falling(0); i < len(l.edges); {
		if !idle(i) {
			i = l.falling(i + 1)
			continue
		}
		r := d.canFrame(l, l.edges[i], esiDominant)
		if r.it.Fault != None && r.it.Flags&BRS != 0 {
			// Not a dominant ESI after all, perhaps. Reading it again costs
			// nothing in truth: the CRC lets no wrong guess through.
			for _, guess := range []int{0, 1, -1, 2, -2} {
				if p := d.canFrame(l, l.edges[i], guess); p.it.Fault == None && !p.cut {
					r = p
					break
				}
			}
		}
		if r.cut {
			break
		}
		if r.it.Fault != None {
			// It goes on until the bus is idle again.
			k := l.falling(l.after(r.b))
			for k < len(l.edges) && !idle(k) {
				k = l.falling(k + 1)
			}
			r.it.To = sample(l.since(k))
			if k == len(l.edges) && (!l.level(k) || l.last-l.since(k) < canIdle*spb) {
				r.it.To = sample(l.last)
			}
			items = append(items, r.it)
			i = k
			continue
		}
		items = append(items, r.it)
		i = l.falling(l.after(r.b))
	}
	return items
}

// The bit after the switch to the data rate is ESI, dominant unless the sender
// is error passive. If it is not, the edge the reader goes by is a later one,
// and which bit it begins depends on the sender's sample point; a guess is how
// many bits it is from where canNodeSample puts it.
const esiDominant = math.MaxInt

// A canReader reads one frame, bit by bit.
type canReader struct {
	l       *line
	it      Item
	b       float64 // where the next bit begins
	from    float64 // where the last one did
	spb     float64
	cut     bool // the capture ended
	last    bool // the last bit
	run     int  // how many there were like it
	stuffed int  // the stuff bits so far
	n       int  // the bits so far without them
	crc15   uint32
	crc17   uint32
	crc21   uint32
}

// raw reads a bit as it is on the bus. A fault or the capture's end leaves the
// reader where it was, reading recessive.
func (r *canReader) raw() bool {
	if r.it.Fault != None || r.cut {
		return true
	}
	at := r.b + canSample*r.spb
	if at >= r.l.last {
		r.cut = true
		return true
	}
	i := r.l.after(at)
	v := r.l.level(i)
	r.from = r.b
	r.b += r.spb
	// Nodes keep time by the edges from recessive to dominant, and so does this.
	if v {
		if e := r.l.edge(i); math.Abs(e-r.b) < 0.45*r.spb {
			r.b = e
		}
	}
	return v
}

// bit reads a bit of the stuffed part of a frame, past the stuff bit there is
// after five alike.
func (r *canReader) bit() bool {
	if r.run == 5 {
		v := r.raw()
		if r.fail(v == r.last) {
			return true
		}
		r.last, r.run = v, 1
		r.stuffed++
		r.fdCRC(v)
	}
	v := r.raw()
	if v == r.last && r.run > 0 {
		r.run++
	} else {
		r.last, r.run = v, 1
	}
	if r.it.Fault == None && !r.cut {
		r.n++
	}
	r.crc15 = crcBit(r.crc15, 0x4599, 15, v)
	r.fdCRC(v)
	return v
}

// fail makes a stuff error of the bit just read, if it is one.
func (r *canReader) fail(bad bool) bool {
	if bad && r.it.Fault == None && !r.cut {
		r.it.Fault = Stuff
		if !r.last {
			r.it.Fault = ErrorFrame
		}
	}
	return bad
}

func (r *canReader) form(ok bool) {
	if !ok && r.it.Fault == None && !r.cut {
		r.it.Fault = Form
	}
}

func (r *canReader) fdCRC(v bool) {
	r.crc17 = crcBit(r.crc17, 0x1685b, 17, v)
	r.crc21 = crcBit(r.crc21, 0x102899, 21, v)
}

func crcBit(crc, poly uint32, width int, v bool) uint32 {
	top := crc>>(width-1)&1 == 1
	crc = crc << 1 & (1<<width - 1)
	if top != v {
		crc ^= poly
	}
	return crc
}

func (r *canReader) num(n int) uint32 {
	var v uint32
	for range n {
		v <<= 1
		if r.bit() {
			v |= 1
		}
	}
	return v
}

// canFrame reads the frame that starts at s, with a guess at the bit after the
// switch to the data rate if there is one.
func (d Decoder) canFrame(l *line, s float64, guess int) *canReader {
	nominal := l.rate / float64(d.Rate)
	r := &canReader{l: l, b: s, spb: nominal, crc17: 1 << 16, crc21: 1 << 20}
	it := &r.it
	it.From = sample(s)
	r.form(!r.bit()) // the start of frame
	id := r.num(11)
	remote := r.bit() // RTR; in an extended frame SRR, in an FD one RRS
	if r.bit() {
		it.Flags |= Extended
		id = id<<18 | r.num(18)
		remote = r.bit()
	}
	if it.Fault != None || r.cut {
		return r
	}
	it.Value, it.HaveID = id, true

	fd := r.bit()
	data := nominal
	switch {
	case fd:
		it.Flags |= FD
		r.form(!r.bit()) // res, which is recessive in CAN XL
		if r.bit() && it.Fault == None && !r.cut {
			it.Flags |= BRS
			if d.DataRate == 0 {
				it.Fault = NoRate
				return r
			}
			data = l.rate / float64(d.DataRate)
			r.faster(nominal, data, guess)
		}
		if r.bit() {
			it.Flags |= ESI
		}
	default:
		if remote {
			it.Flags |= Remote
		}
		if it.Flags&Extended != 0 {
			r.bit() // r0; receivers take it either way
		}
	}
	it.DLC = uint8(r.num(4))
	if it.Fault != None || r.cut {
		return r
	}
	size := min(int(it.DLC), 8)
	if fd {
		size = [16]int{0, 1, 2, 3, 4, 5, 6, 7, 8, 12, 16, 20, 24, 32, 48, 64}[it.DLC]
	} else if remote {
		size = 0
	}
	start := r.n
	buf := make([]byte, 0, size)
	for range size {
		b := byte(r.num(8))
		if it.Fault != None || r.cut {
			break
		}
		buf = append(buf, b)
	}
	it.Data = buf
	if it.Fault != None || r.cut {
		// The last five bits were the start of what went wrong, not data.
		it.Data = buf[:min(len(buf), max(0, r.n-5-start)/8)]
		return r
	}

	bad := false
	if fd {
		bad = r.fdSequence(size)
	} else {
		want := r.crc15
		bad = r.num(15) != want
		if r.run == 5 { // the last of the CRC may be followed by a stuff bit
			r.fail(r.raw() == r.last)
		}
	}
	r.form(r.raw()) // the CRC delimiter
	if it.Flags&BRS != 0 {
		r.slower(nominal, data)
	}
	if bad && it.Fault == None {
		// Before what follows is looked at: a node that saw it too says so with
		// an error frame, which is not what is wrong with this one.
		it.Fault = CRC
	}
	r.end(nominal)
	return r
}

// fdSequence reads the stuff count and the CRC of an FD frame, in which every
// fifth bit is the inverse of the one before it, and says whether either is
// wrong.
func (r *canReader) fdSequence(size int) (bad bool) {
	width, stuffed := 17, r.stuffed
	if size > 16 {
		width = 21
	}
	n := 0
	num := func(k int, each func(bool)) (v uint32) {
		for range k {
			if n%4 == 0 {
				f := r.raw()
				r.fail(f == r.last)
				r.last = f
			}
			n++
			r.last = r.raw()
			each(r.last)
			v <<= 1
			if r.last {
				v |= 1
			}
		}
		return v
	}
	count := num(4, r.fdCRC)
	want := r.crc17
	if width == 21 {
		want = r.crc21
	}
	crc := num(width, func(bool) {})
	gray := uint32(stuffed%8) ^ uint32(stuffed%8)>>1
	return count>>1 != gray || bits.OnesCount32(count)%2 != 0 || crc != want
}

// faster goes over to the data rate, in the BRS bit just read. That bit is long
// up to the sender's sample point, which is not known; but the bit after it,
// ESI, begins with an edge if it is dominant.
func (r *canReader) faster(nominal, data float64, guess int) {
	r.spb = data
	if r.cut {
		return
	}
	at := r.from + canNodeSample*nominal + (1-canNodeSample)*data
	e := r.l.edge(r.l.falling(r.l.after(r.from + 0.5*nominal)))
	switch {
	case guess == esiDominant:
		if e < r.from+nominal+data/2 {
			at = e
		}
	case e < at+12*data:
		at = e - max(1, math.Round((e-at)/data)+float64(guess))*data
	}
	r.b = at
}

// slower goes back to the nominal rate, in the CRC delimiter just read. The
// acknowledgement after it begins with an edge if there is one.
func (r *canReader) slower(nominal, data float64) {
	r.spb = nominal
	if r.it.Fault != None || r.cut {
		return
	}
	at := r.from + canNodeSample*data + (1-canNodeSample)*nominal
	if e := r.l.edge(r.l.falling(r.l.after(r.from + 0.5*data))); e < at+1.5*nominal {
		at = e
	}
	r.b = at
}

// end reads from the acknowledgement to the end of the frame: seven recessive
// bits after the acknowledgement's delimiter.
func (r *canReader) end(nominal float64) {
	ack := r.b
	acked := !r.raw()
	if r.it.Fault != None || r.cut {
		return
	}
	from := ack + nominal
	if acked {
		r.it.Flags |= Acked
		// In an FD frame it may be two bits long, for the nodes' distances.
		from = r.l.edge(r.l.after(ack + canSample*nominal))
		if from > r.l.last {
			r.cut = true
			return
		}
		long := 1.5
		if r.it.Flags&FD != 0 {
			long = 2.5
		}
		r.form(from-ack < long*nominal)
	}
	if from+8*nominal > r.l.last {
		r.cut = true
		return
	}
	r.form(r.l.edge(r.l.after(from+0.1*nominal)) > from+7.5*nominal)
	r.b = from + 7.5*nominal
	r.it.To = sample(from + 8*nominal)
}
