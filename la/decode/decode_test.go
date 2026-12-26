package decode

import (
	"bytes"
	"math"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trukeio/ktest/la"
)

// capture samples signals for a time.
func capture(t testing.TB, rate uint64, d time.Duration, sigs ...la.Signal) *la.Capture {
	t.Helper()
	cfg := la.Config{Rate: rate}
	c, err := la.Run(&la.Sim{Signals: sigs, Fast: true}, la.Options{Config: cfg, Samples: cfg.Samples(d)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func signal(t testing.TB, s string) la.Signal {
	t.Helper()
	sig, err := la.ParseSignal(s)
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

func parse(t testing.TB, s string) Decoder {
	t.Helper()
	d, err := Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func texts(d Decoder, items []Item) []string {
	var out []string
	for _, i := range items {
		out = append(out, d.Text(i))
	}
	return out
}

// levels is a signal of levels written as 0 and 1, a bit each at a rate, and
// high after them.
func levels(rate float64, s string) la.Signal {
	s = strings.ReplaceAll(s, " ", "")
	return func(n, r uint64) bool {
		k := int(float64(n) / float64(r) * rate)
		return k >= len(s) || s[k] == '1'
	}
}

func TestParse(t *testing.T) {
	for in, want := range map[string]string{
		"uart:d0:115200":    "uart:d0:115200:8N1",
		"uart:d15:9.6k:7E2": "uart:d15:9600:7E2",
		"lin:d1:19200":      "lin:d1:19200",
		"can:d2:500k":       "can:d2:500000",
		"can:d2:500k/2M":    "can:d2:500000/2000000",
	} {
		if d := parse(t, in); d.String() != want || parse(t, want) != d {
			t.Errorf("%s is read as %s", in, d)
		}
	}
	for _, in := range []string{"", "uart", "uart:d0", "uart:0:9600", "uart:d16:9600", "uart:d0:0", "uart:d0:0.1", "uart:d0:x", "uart:d0:9600:8X1",
		"uart:d0:9600:4N1", "uart:d0:9600:8N3", "uart:d0:9600/19200", "lin:d0:19200:8N1", "can:d0:500k/250k", "can:d0:500k:", "i2c:d0:100k"} {
		if d, err := Parse(in); err == nil {
			t.Errorf("%q is read as %s", in, d)
		}
	}
	d := parse(t, "can:d2:500k/2M")
	if err := d.Check(la.Config{Rate: 6_000_000}); err == nil {
		t.Error("three samples a bit are taken")
	}
	if err := d.Check(la.Config{Rate: 8_000_000}); err != nil {
		t.Error(err)
	}
	if err := parse(t, "lin:d9:19200").Check(la.Config{Rate: 1_000_000}); err == nil {
		t.Error("input 9 of 8 is taken")
	}
}

// The CRCs give the check values of the catalogue of parametrised CRCs, for
// "123456789" begun at zero.
func TestCRC(t *testing.T) {
	for _, c := range []struct {
		poly, want uint32
		width      int
	}{{0x4599, 0x059e, 15}, {0x1685b, 0x04f03, 17}, {0x102899, 0x0ed841, 21}} {
		var crc uint32
		for _, b := range []byte("123456789") {
			for i := 7; i >= 0; i-- {
				crc = crcBit(crc, c.poly, c.width, b>>i&1 == 1)
			}
		}
		if crc != c.want {
			t.Errorf("CRC-%d is %#x, want %#x", c.width, crc, c.want)
		}
	}
}

func TestUART(t *testing.T) {
	text := "Hi, \x00\xff~"
	for _, tc := range []struct {
		rate uint64
		baud string
		off  uint64 // the sender's
	}{{1_000_000, "115200", 115200}, {24_000_000, "115200", 115200}, {480_000, "115200", 115200},
		{1_000_000, "115200", 118000}, {1_000_000, "115200", 112500}, {12_000_000, "3M", 3_000_000}} {
		d := parse(t, "uart:d0:"+tc.baud)
		c := capture(t, tc.rate, time.Duration(float64(time.Second)*200/float64(tc.off)), la.UART(tc.off, text))
		var got []byte
		for _, i := range d.Decode(c) {
			if i.Fault != None || i.Flags != 0 {
				t.Errorf("%d at %d: %s, flags %d", tc.off, tc.rate, d.Text(i), i.Flags)
			}
			got = append(got, byte(i.Value))
		}
		want := bytes.Repeat([]byte(text), 3)
		if len(got) < len(text)*2 || !bytes.Equal(got, want[:len(got)]) {
			t.Errorf("%d at %d: %q", tc.off, tc.rate, got)
		}
	}
}

func TestUARTForms(t *testing.T) {
	const idle = "111111111111"
	for _, tc := range []struct{ form, line, want string }{
		{"8N1", idle + "0 10000010 1", "A 41"},
		{"7E1", idle + "0 1000001 0 1", "A 41"},
		{"7O1", idle + "0 1000001 1 1", "A 41"},
		{"7E1", idle + "0 1000001 1 1", "A 41 parity error"},
		{"9N2", idle + "0 100000101 11", "141"},
		{"8N1", idle + "0 10000010 0 1", "A 41 framing error"},
		{"8N2", idle + "0 10000010 10 1", "A 41 framing error"},
		{"8N1", idle + "0 00000000 0 0000000 1 0 01000010 1", "break, B 42"},
		{"8N1", idle + "0 10000010", ""}, // the capture ends in it
	} {
		d := parse(t, "uart:d0:1k:"+tc.form)
		c := capture(t, 100_000, time.Duration(len(strings.ReplaceAll(tc.line, " ", "")))*time.Millisecond, levels(1000, tc.line))
		if got := strings.Join(texts(d, d.Decode(c)), ", "); got != tc.want {
			t.Errorf("%s of %s: %q, want %q", tc.form, tc.line, got, tc.want)
		}
	}
	// Begun in the middle of a character, what is read is marked as unsure
	// until the line has been idle.
	d := parse(t, "uart:d0:1k")
	items := d.Decode(capture(t, 100_000, 60*time.Millisecond, levels(1000, "0010 1 0 10000010 1 "+idle+"0 10000010 1")))
	if n := len(items); n < 2 || items[0].Flags&Unsure == 0 || items[n-1].Flags != 0 || items[n-1].Value != 'A' {
		t.Errorf("%v", items)
	}
	// A spike is not a start bit.
	c := &la.Capture{Config: la.Config{Rate: 100_000}, Last: 5000, Init: 1}
	for _, x := range []struct {
		at uint64
		v  uint64
	}{{2000, 0}, {2010, 1}} {
		c.Changes = append(c.Changes, la.Change(x.at<<16|x.v))
	}
	if items := d.Decode(c); len(items) != 0 {
		t.Errorf("a spike is %v", texts(d, items))
	}
}

func TestLIN(t *testing.T) {
	d := parse(t, "lin:d0:19200")
	for _, tc := range []struct {
		sig   string
		want  string
		flags uint8
	}{
		{"lin:19200:23#0102FF", "23 [3] 01 02 FF", Enhanced},
		{"lin:19200:00#00", "00 [1] 00", Enhanced},
		{"lin:19200:3B#0000000000000000", "3B [8] 00 00 00 00 00 00 00 00", Enhanced},
		{"lin:19200:15#FFFFFFFFFFFFFFFF", "15 [8] FF FF FF FF FF FF FF FF", Enhanced},
		{"lin:19200:3C#7F06B2", "3C [3] 7F 06 B2", 0},
		{"lin:19200:11", "11 no response", NoResponse},
		// The slave follows the master's clock, and so must this.
		{"lin:21000:23#0102FF", "23 [3] 01 02 FF", Enhanced},
		{"lin:17600:23#0102FF", "23 [3] 01 02 FF", Enhanced},
		{"lin:9600:23#01", "no sync", 0},
	} {
		for _, rate := range []uint64{100_000, 1_000_000} {
			items := d.Decode(capture(t, rate, 60*time.Millisecond, signal(t, tc.sig)))
			if len(items) < 3 {
				t.Errorf("%s at %d: %d frames", tc.sig, rate, len(items))
			}
			for _, i := range items {
				if got := d.Text(i); got != tc.want || i.Flags != tc.flags {
					t.Errorf("%s at %d: %q, flags %d", tc.sig, rate, got, i.Flags)
					break
				}
			}
		}
	}
	// A frame made by hand: break, delimiter, 0x55, then characters.
	char := func(b byte) string {
		s := "0"
		for i := range 8 {
			s += string('0' + b>>i&1)
		}
		return s + "1"
	}
	frame := func(bs ...byte) string {
		s := strings.Repeat("1", 20) + strings.Repeat("0", 13) + "1" + char(0x55)
		for _, b := range bs {
			s += char(b)
		}
		return s + strings.Repeat("1", 20)
	}
	for _, tc := range []struct {
		line, want string
	}{
		{frame(0xe2, 1, 2), "22 [1] 01 checksum error"},
		{frame(0x22, 1, 0xfe), "22 [1] 01 parity error"},
		{frame(0xe2, 1), "22 one byte response"},
		{strings.Repeat("1", 20) + strings.Repeat("0", 20) + strings.Repeat("1", 30), "no sync"},
	} {
		c := capture(t, 1_000_000, time.Duration(float64(len(tc.line))/19200*1e9), levels(19200, tc.line))
		if got := strings.Join(texts(d, d.Decode(c)), ", "); got != tc.want {
			t.Errorf("%q, want %q", got, tc.want)
		}
	}
}

func randomFrame(rng *rand.Rand) la.CANFrame {
	f := la.CANFrame{ID: rng.Uint32() & 0x7ff, Extended: rng.Intn(3) == 0, NoAck: rng.Intn(8) == 0}
	if f.Extended {
		f.ID = rng.Uint32() & (1<<29 - 1)
	}
	if rng.Intn(4) == 0 { // the most stuff bits
		f.ID = []uint32{0, 0x7ff}[rng.Intn(2)]
	}
	n := rng.Intn(9)
	switch rng.Intn(5) {
	case 0:
		f.Remote, n = true, 0
	case 1, 2:
		f.FD, f.BRS, f.ESI = true, rng.Intn(4) > 0, rng.Intn(3) == 0
		n = []int{0, 1, 2, 5, 7, 8, 12, 16, 20, 24, 32, 48, 64}[rng.Intn(13)]
	}
	f.Data = make([]byte, n)
	for i := range f.Data {
		f.Data[i] = []byte{0, 0xff, 0x55, byte(rng.Int())}[rng.Intn(4)]
	}
	return f
}

// Frames as they were sent, whatever the nodes' sample points and however far
// off the sender's clock is, within what CAN allows.
func TestCAN(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for _, tc := range []struct {
		rate, bits, data uint64
		off              float64
	}{
		{24_000_000, 500_000, 2_000_000, 0},
		{24_000_000, 500_000, 2_000_000, 0.004},
		{24_000_000, 500_000, 2_000_000, -0.004},
		{12_000_000, 500_000, 2_000_000, 0},
		{24_000_000, 500_000, 5_000_000, 0},
		{24_000_000, 1_000_000, 4_000_000, 0},
		{2_000_000, 125_000, 500_000, 0},
	} {
		d := Decoder{Protocol: CAN, Rate: tc.bits, DataRate: tc.data}
		for range 6 {
			sp := la.CANFrame{SamplePoint: 0.7 + 0.18*rng.Float64(), DataSamplePoint: 0.6 + 0.25*rng.Float64()}
			var frames []la.CANFrame
			for range 40 {
				f := randomFrame(rng)
				f.SamplePoint, f.DataSamplePoint = sp.SamplePoint, sp.DataSamplePoint
				frames = append(frames, f)
			}
			sig, err := la.CAN(uint64(float64(tc.bits)*(1+tc.off)), uint64(float64(tc.data)*(1+tc.off)), frames...)
			if err != nil {
				t.Fatal(err)
			}
			items := d.Decode(capture(t, tc.rate, time.Duration(12_000*1e9/float64(tc.bits)), sig))
			if len(items) < 40 {
				t.Errorf("%+v: %d frames", tc, len(items))
			}
			for k, i := range items {
				f := frames[k%len(frames)]
				var flags uint8
				for bit, on := range map[uint8]bool{Extended: f.Extended, Remote: f.Remote, FD: f.FD, BRS: f.BRS, ESI: f.ESI, Acked: !f.NoAck} {
					if on {
						flags |= bit
					}
				}
				if i.Fault != None || i.Value != f.ID || i.Flags != flags || !bytes.Equal(i.Data, f.Data) || !i.HaveID {
					t.Errorf("%+v, sample points %.2f %.2f: frame %d is %q flags %06b, sent %+v", tc, sp.SamplePoint, sp.DataSamplePoint, k, d.Text(i), i.Flags, f)
					break
				}
			}
		}
	}
}

// What is wrong with a frame is said, and the next one is read all the same.
func TestCANFaults(t *testing.T) {
	const rate = 8_000_000
	d := parse(t, "can:d0:500k")
	good := capture(t, rate, 1500*time.Microsecond, signal(t, "can:500k:123#DEADBEEF;456#01"))
	first := d.Decode(good)[0]
	// force holds the line at a level for some bits of the first frame.
	force := func(v bool, bit, n float64) *la.Capture {
		c := *good
		from, to := first.From+uint64(bit*16), first.From+uint64((bit+n)*16)
		c.Changes = nil
		prev := c.Init
		sig := lineOf(good, 0)
		for i := c.First + 1; i < c.Last; i++ {
			w := uint16(0)
			if x := sig.high(float64(i)); i >= from && i < to && v || (i < from || i >= to) && x {
				w = 1
			}
			if w != prev {
				c.Changes = append(c.Changes, la.Change(i<<16|uint64(w)))
				prev = w
			}
		}
		return &c
	}
	for _, tc := range []struct {
		name string
		c    *la.Capture
		want string
	}{
		{"nothing", good, "123 [4] DE AD BE EF"},
		{"an error frame in the data", force(false, 30, 12), "123 [1] DE error frame"},
		{"an error frame in the identifier", force(false, 4, 12), "error frame"},
		{"a sender that stops", force(true, 30, 45), "123 [1] DE stuff error"},
	} {
		got := texts(d, d.Decode(tc.c))
		if len(got) < 2 || got[0] != tc.want || !slices.Contains(got, "456 [1] 01") {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
	// One bit turned over somewhere is never a good frame.
	for bit := 1; bit < 75; bit++ {
		at := float64(first.From) + (float64(bit)+0.5)*16
		c := force(!lineOf(good, 0).high(at), float64(bit), 1)
		for _, i := range d.Decode(c) {
			if s := d.Text(i); i.From < first.To && i.Fault == None && s != "456 [1] 01" && !strings.HasSuffix(s, " not acknowledged") {
				t.Errorf("with bit %d turned over: %s", bit, s)
			}
		}
	}
	// A switch to a rate that was not given.
	got := texts(d, d.Decode(capture(t, rate, time.Millisecond, signal(t, "can:500k/2M:123##1AABB;456#01"))))
	if len(got) < 2 || got[0] != "123 FD data rate not given" || got[1] != "456 [1] 01" {
		t.Errorf("no data rate: %q", got)
	}
}

// Whatever is on the line, the items are in order, apart, inside the capture,
// and the cut end is not held against anyone.
func TestNoise(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	decoders := []Decoder{parse(t, "uart:d0:100k"), parse(t, "uart:d0:100k:7E2"), parse(t, "lin:d0:100k"), parse(t, "can:d0:100k/250k")}
	sigs := []la.Signal{signal(t, "uart:100k:hello"), signal(t, "lin:100k:23#0102"), signal(t, "can:100k/250k:123#DEADBEEF;123##1AABB")}
	goodCAN := 0
	for round := range 400 {
		c := &la.Capture{Config: la.Config{Rate: 1_000_000}, First: 1000}
		c.Last = c.First + uint64(rng.Intn(6000))
		clean := round%2 == 0
		v := uint16(rng.Intn(2))
		for i := c.First; i < c.Last; i++ {
			w := v
			if clean {
				w = 0
				if sigs[round/2%len(sigs)](i+uint64(round)*77, c.Rate) {
					w = 1
				}
			} else if rng.Float64() < math.Pow(10, -1-float64(round%3)/2) {
				w ^= 1
			}
			if i == c.First {
				c.Init = w
			} else if w != v {
				c.Changes = append(c.Changes, la.Change(i<<16|uint64(w)))
			}
			v = w
		}
		for k, d := range decoders {
			prev := c.First
			items := d.Decode(c)
			for n, i := range items {
				if i.From < prev || i.To < i.From || i.To > c.Last {
					t.Fatalf("round %d, %s: item %d is %d to %d, after %d, in %d to %d", round, d, n, i.From, i.To, prev, c.First, c.Last)
				}
				prev = i.To
				if d.Text(i) == "" {
					t.Fatalf("round %d, %s: item %d says nothing", round, d, n)
				}
				if !clean && k == 3 && i.Fault == None {
					goodCAN++
				}
				// A whole signal, cut anywhere, has no faults of its own once
				// it has been idle.
				if own := []int{0, 2, 3}[round/2%3]; clean && k == own && i.Fault != None && n > 0 {
					t.Errorf("round %d, %s: item %d of %d is %q", round, d, n, len(items), d.Text(i))
				}
			}
		}
	}
	if goodCAN > 0 {
		t.Errorf("%d good CAN frames in noise", goodCAN)
	}
}

func BenchmarkCAN(b *testing.B) {
	d := parse(b, "can:d0:500k")
	c := capture(b, 8_000_000, time.Second, signal(b, "can:500k:123#DEADBEEF00112233"))
	b.ReportMetric(float64(len(c.Changes)), "changes")
	for b.Loop() {
		d.Decode(c)
	}
}
