package la

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math/bits"
	"sort"
	"strconv"
	"strings"
)

// Simulated buses: what lin and can signals carry. They are written out bit by
// bit, apart from the decoders, so that each can be held to the other.

// A stretch is a level and how long it is held, in seconds.
type stretch struct {
	high bool
	secs float64
}

// repeated is a signal that plays stretches over and over.
func repeated(ss []stretch) Signal {
	ends := make([]float64, len(ss))
	t := 0.0
	for i, s := range ss {
		t += s.secs
		ends[i] = t
	}
	return func(n, rate uint64) bool {
		x := float64(n) / float64(rate)
		x -= float64(uint64(x/t)) * t
		i := sort.SearchFloat64s(ends, x)
		if i < len(ends) && ends[i] == x {
			i++
		}
		return ss[i%len(ss)].high
	}
}

// LIN sends a frame, header and response, over and over with a pause of twenty
// bits. Its checksum is of the enhanced kind, but classic for the diagnostic
// identifiers 60 and 61. Without data there is a header alone.
func LIN(baud uint64, id byte, data []byte) Signal {
	bit := 1 / float64(baud)
	id &= 0x3f
	p0 := bits.OnesCount8(id&0b010111) & 1
	p1 := 1 - bits.OnesCount8(id&0b111010)&1
	pid := id | byte(p0<<6) | byte(p1<<7)
	out := []stretch{{true, 20 * bit}, {false, 13 * bit}, {true, bit}}
	send := func(b byte) {
		out = append(out, stretch{false, bit})
		for i := range 8 {
			out = append(out, stretch{b>>i&1 == 1, bit})
		}
		out = append(out, stretch{true, bit})
	}
	send(0x55)
	send(pid)
	if len(data) > 0 {
		sum := 0
		if id < 60 {
			sum = int(pid)
		}
		for _, b := range data {
			send(b)
			sum += int(b)
		}
		// The sum modulo 255, in which 255 stands for 0 unless all was 0.
		m := sum % 255
		if m == 0 && sum > 0 {
			m = 255
		}
		send(byte(255 - m))
	}
	return repeated(out)
}

// A CANFrame is a frame to simulate.
type CANFrame struct {
	ID       uint32
	Extended bool
	Remote   bool
	FD       bool
	BRS, ESI bool
	Data     []byte
	NoAck    bool

	// SamplePoint and DataSamplePoint are where the sender switches between its
	// rates, as parts of a bit; 0 is 0.8 for both.
	SamplePoint, DataSamplePoint float64
}

// ParseCANFrame reads a frame as can-utils' cansend writes one: 123#DEADBEEF,
// 12345678#01 with a 29-bit identifier, 123#R, and 123##1AABB for CAN FD, whose
// first digit has 1 for BRS and 2 for ESI.
func ParseCANFrame(s string) (CANFrame, error) {
	var f CANFrame
	bad := fmt.Errorf("la: CAN frame %q: want 123#DEADBEEF, 12345678#01, 123#R or 123##1AABB", s)
	id, data, ok := strings.Cut(s, "#")
	n, err := strconv.ParseUint(id, 16, 32)
	if !ok || err != nil {
		return f, bad
	}
	f.ID = uint32(n)
	switch {
	case len(id) == 3 && n < 1<<11:
	case len(id) == 8 && n < 1<<29:
		f.Extended = true
	default:
		return f, bad
	}
	limit := 8
	if strings.HasPrefix(data, "#") {
		if len(data) < 2 || data[1] < '0' || data[1] > '3' {
			return f, bad
		}
		f.FD, f.BRS, f.ESI = true, data[1]&1 != 0, data[1]&2 != 0
		data, limit = data[2:], 64
	} else if data == "R" {
		f.Remote, data = true, ""
	}
	if f.Data, err = hex.DecodeString(data); err != nil || len(f.Data) > limit {
		return f, bad
	}
	if canDLC(len(f.Data)) < 0 {
		return f, fmt.Errorf("la: CAN frame %q: an FD frame has no more than 8, or 12, 16, 20, 24, 32, 48 or 64 bytes", s)
	}
	return f, nil
}

func canDLC(n int) int {
	if n <= 8 {
		return n
	}
	for i, size := range []int{12, 16, 20, 24, 32, 48, 64} {
		if n == size {
			return 9 + i
		}
	}
	return -1
}

// divide is the remainder of the bits, with as many zeros after them as the
// polynomial has, by the polynomial, both written most significant first.
func divide(msg []bool, poly string) []bool {
	n := len(poly) - 1
	m := append(append([]bool{}, msg...), make([]bool, n)...)
	for i := range msg {
		if !m[i] {
			continue
		}
		for k, c := range poly {
			m[i+k] = m[i+k] != (c == '1')
		}
	}
	return m[len(msg):]
}

// The generators, from ISO 11898-1.
const (
	canPoly15 = "1100010110011001"
	canPoly17 = "110110100001011011"
	canPoly21 = "1100000010100010011001"
)

// stretches is a frame on the bus, from its start to the end of the pause of
// three bits after it.
func (f CANFrame) stretches(rate, dataRate uint64) []stretch {
	slow, fast := 1/float64(rate), 1/float64(rate)
	if f.FD && f.BRS {
		fast = 1 / float64(dataRate)
	}
	sp, dsp := f.SamplePoint, f.DataSamplePoint
	if sp == 0 {
		sp = 0.8
	}
	if dsp == 0 {
		dsp = 0.8
	}
	var plain []bool
	num := func(v uint32, n int) {
		for i := n - 1; i >= 0; i-- {
			plain = append(plain, v>>i&1 == 1)
		}
	}
	flag := func(vs ...bool) { plain = append(plain, vs...) }
	flag(false)
	if f.Extended {
		num(f.ID>>18, 11)
		flag(true, true)
		num(f.ID&(1<<18-1), 18)
		flag(f.Remote)
	} else {
		num(f.ID, 11)
		flag(f.Remote, false)
	}
	brs := -1
	switch {
	case f.FD:
		flag(true, false, f.BRS, f.ESI)
		brs = len(plain) - 2
	case f.Extended:
		flag(false, false)
	default:
		flag(false)
	}
	num(uint32(canDLC(len(f.Data))), 4)
	for _, b := range f.Data {
		num(uint32(b), 8)
	}
	if !f.FD {
		flag(divide(plain, canPoly15)...)
	}

	var out []stretch
	var sent []bool // with the stuff bits
	bit := slow
	stuffed := 0
	put := func(v bool, secs float64) {
		out = append(out, stretch{v, secs})
		sent = append(sent, v)
	}
	alike := func() bool {
		n := len(sent)
		if n < 5 {
			return false
		}
		for _, v := range sent[n-5:] {
			if v != sent[n-1] {
				return false
			}
		}
		return true
	}
	for i, v := range plain {
		if i == brs && v {
			put(v, sp*slow+(1-dsp)*fast)
			bit = fast
		} else {
			put(v, bit)
		}
		if alike() && !(f.FD && i == len(plain)-1) {
			put(!v, bit)
			stuffed++
		}
	}
	if f.FD {
		gray := []string{"0000", "0011", "0110", "0101", "1100", "1111", "1010", "1001"}[stuffed%8]
		var tail []bool
		for _, c := range gray {
			tail = append(tail, c == '1')
		}
		poly := canPoly17
		if len(f.Data) > 16 {
			poly = canPoly21
		}
		// Beginning the division with a one and zeros is adding them to the
		// first bits of the message, the first of which is the start of frame.
		msg := append(append([]bool{}, sent...), tail...)
		msg[0] = !msg[0]
		tail = append(tail, divide(msg, poly)...)
		for i, v := range tail {
			if i%4 == 0 {
				put(!sent[len(sent)-1], bit)
			}
			put(v, bit)
		}
	}
	if bit != slow {
		put(true, dsp*fast+(1-sp)*slow)
	} else {
		put(true, slow)
	}
	put(f.NoAck, slow)
	return append(out, stretch{true, (1 + 7 + 3) * slow})
}

// CAN sends frames one after another, over and over, with a pause of ten bits
// after each round. dataRate is for the FD frames that switch to it.
func CAN(rate, dataRate uint64, frames ...CANFrame) (Signal, error) {
	out := []stretch{{true, 10 / float64(rate)}}
	for _, f := range frames {
		if f.BRS && dataRate < rate {
			return nil, errors.New("la: a frame with BRS needs a data rate, as in can:500k/2M:123##1AABB")
		}
		out = append(out, f.stretches(rate, dataRate)...)
	}
	return repeated(out), nil
}

// parseBus reads the arguments of a lin or a can signal.
func parseBus(kind, arg string) (Signal, error) {
	rates, text, _ := strings.Cut(arg, ":")
	slow, fast, fd := strings.Cut(rates, "/")
	rate, err := ParseRate(slow)
	if err != nil {
		return nil, err
	}
	if kind == "lin" {
		id, data, _ := strings.Cut(text, "#")
		n, err := strconv.ParseUint(id, 16, 8)
		b, err2 := hex.DecodeString(data)
		if fd || err != nil || err2 != nil || n > 0x3f || len(b) > 8 {
			return nil, fmt.Errorf("la: LIN frame %q: want 23#0102, or 23 for a header alone", text)
		}
		return LIN(rate, byte(n), b), nil
	}
	var data uint64
	if fd {
		if data, err = ParseRate(fast); err != nil {
			return nil, err
		}
	}
	var frames []CANFrame
	for _, one := range strings.Split(text, ";") {
		f, err := ParseCANFrame(one)
		if err != nil {
			return nil, err
		}
		frames = append(frames, f)
	}
	return CAN(rate, data, frames...)
}
