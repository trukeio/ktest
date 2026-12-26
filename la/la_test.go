package la

import (
	"bytes"
	"math/rand"
	"strings"
	"testing"
	"time"
)

// The start command against what libsigrok's fx2lafw driver sends.
func TestStartCommand(t *testing.T) {
	for _, c := range []struct {
		cfg  Config
		want [3]byte
	}{
		{Config{24_000_000, false}, [3]byte{0x40, 0, 1}},
		{Config{12_000_000, true}, [3]byte{0x60, 0, 3}},
		{Config{1_000_000, false}, [3]byte{0x40, 0, 47}},
		{Config{100_000, false}, [3]byte{0x40, 1, 223}},
		{Config{20_000, false}, [3]byte{0x00, 5, 219}}, // 48 MHz needs too long a delay
		{Config{15_000_000, false}, [3]byte{0x00, 0, 1}},
	} {
		got, err := c.cfg.start()
		if err != nil || got != c.want {
			t.Errorf("%+v: % x, %v; want % x", c.cfg, got, err, c.want)
		}
	}
	for _, cfg := range []Config{{48_000_000, false}, {24_000_000, true}, {10_000, false}, {7_000_000, false}, {0, false}} {
		if _, err := cfg.start(); err == nil {
			t.Errorf("%+v accepted", cfg)
		}
	}
}

// chunks is a Source that gives fixed samples in reads of random sizes.
type chunks struct {
	p   []byte
	rng *rand.Rand
}

func (s chunks) Stream(cfg Config, _ <-chan struct{}, sink func([]byte, time.Time) bool) (time.Time, error) {
	t := time.Now()
	for p := s.p; len(p) > 0; {
		n := min((1+s.rng.Intn(40))*cfg.Width(), len(p))
		if !sink(p[:n], t) {
			break
		}
		p = p[n:]
	}
	return t, nil
}

// Every capture is held to the samples it came from, by a reading of the
// options that looks at one sample at a time.
func TestCaptureAgainstSamples(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	triggered := 0
	for round := range 3000 {
		cfg := Config{Rate: 1_000_000, Wide: round%2 == 1}
		n := 1 + rng.Intn(400)
		vals := make([]uint16, n)
		var raw []byte
		for i := range vals {
			if i > 0 {
				vals[i] = vals[i-1]
			}
			if rng.Intn(6) == 0 {
				vals[i] = uint16(rng.Intn(8))
				if cfg.Wide {
					vals[i] |= uint16(rng.Intn(2)) << 15
				}
			}
			raw = append(raw, byte(vals[i]))
			if cfg.Wide {
				raw = append(raw, byte(vals[i]>>8))
			}
		}
		o := Options{Config: cfg, Pre: uint64(rng.Intn(60)), Samples: uint64(rng.Intn(120))}
		if rng.Intn(4) > 0 {
			var err error
			spec := []string{"0=r", "1=f,0=1", "2=e", "0=1,1=1", "0=r,1=r,2=0"}[rng.Intn(5)]
			if o.Trigger, err = ParseTrigger(spec); err != nil {
				t.Fatal(err)
			}
		}

		trig := 0
		if o.Trigger != nil {
			for trig = 0; trig < n; trig++ {
				if o.Trigger.match(vals[max(trig-1, 0)], vals[trig]) {
					break
				}
			}
		}
		first, last, end := 0, n, Stopped
		if o.Trigger != nil {
			first = max(0, trig-int(o.Pre))
		}
		if trig < n && o.Samples > 0 && trig+int(o.Samples) <= n {
			last, end = trig+int(o.Samples), Complete
		}

		c, err := Run(chunks{raw, rng}, o, nil)
		if err != nil {
			t.Fatal(err)
		}
		if c.First != uint64(first) || c.Last != uint64(last) || c.End != end {
			t.Fatalf("round %d: [%d,%d) %v, want [%d,%d) %v", round, c.First, c.Last, c.End, first, last, end)
		}
		if want := o.Trigger != nil && trig < n; c.Triggered != want || want && c.Trigger != uint64(trig) {
			t.Fatalf("round %d: triggered %v at %d, want %v at %d", round, c.Triggered, c.Trigger, want, trig)
		}
		if c.Triggered {
			triggered++
		}
		for i := first; i < last; i++ {
			if got := c.Value(uint64(i)); got != vals[i] {
				t.Fatalf("round %d: sample %d is %04x, want %04x", round, i, got, vals[i])
			}
		}
		for _, x := range c.Changes {
			if x.At() <= c.First || x.At() >= c.Last {
				t.Fatalf("round %d: a change at %d, outside (%d,%d)", round, x.At(), c.First, c.Last)
			}
		}
	}
	if triggered < 500 {
		t.Fatalf("only %d rounds triggered", triggered)
	}
}

// Waiting on a busy input must not keep more than the pre-trigger part.
func TestWaitingIsBounded(t *testing.T) {
	raw := make([]byte, 4<<20)
	for i := range raw {
		raw[i] = byte(i & 1)
	}
	raw[len(raw)-1] |= 2
	tr, _ := ParseTrigger("1=r")
	c, err := Run(chunks{raw, rand.New(rand.NewSource(1))}, Options{
		Config: Config{Rate: 1_000_000}, Trigger: tr, Pre: 100, Samples: 1, MaxChanges: 1 << 17}, nil)
	if err != nil || c.End != Complete || !c.Triggered || c.Len() != 101 {
		t.Fatalf("%v, %v, %d samples", err, c.End, c.Len())
	}
	if cap(c.Changes) > 1<<18 {
		t.Errorf("room for %d changes was made while waiting", cap(c.Changes))
	}
}

func TestShortCapturesSayWhy(t *testing.T) {
	cfg := Config{Rate: 1_000_000}
	c, err := Run(&Sim{Signals: []Signal{Square(1000)}, Fast: true, OverrunAt: 12_345}, Options{Config: cfg, Samples: 1_000_000}, nil)
	if err != nil || c.End != Overrun || c.Len() != 12_345 {
		t.Errorf("overrun: %v, %v, %d samples", err, c.End, c.Len())
	}
	c, err = Run(&Sim{Signals: []Signal{Square(1000)}, Fast: true}, Options{Config: cfg, Samples: 1_000_000, MaxChanges: 10}, nil)
	if err != nil || c.End != Full || len(c.Changes) != 10 || c.Last != 5500 {
		t.Errorf("full: %v, %v, %d changes, last %d", err, c.End, len(c.Changes), c.Last)
	}
}

func TestDrift(t *testing.T) {
	for _, ppm := range []float64{-80, 0, 35} {
		c, err := Run(&Sim{Fast: true, PPM: ppm}, Options{Config: Config{Rate: 100_000}, Samples: 1_000_000}, nil)
		if err != nil || !c.HaveDrift || c.Drift < ppm-2 || c.Drift > ppm+2 {
			t.Errorf("%v ppm read as %v (%v), %v", ppm, c.Drift, c.HaveDrift, err)
		}
	}
}

func TestVCD(t *testing.T) {
	c, err := Run(&Sim{Signals: []Signal{Square(6_000_000)}, Fast: true}, Options{Config: Config{Rate: 24_000_000}, Samples: 5}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := c.WriteVCD(&b, []string{"clk"}); err != nil {
		t.Fatal(err)
	}
	s := b.String()
	if !strings.Contains(s, "$var wire 1 ! clk $end") || !strings.HasSuffix(s, "#83\n1!\n#167\n0!\n#208\n") {
		t.Errorf("%s", s)
	}
	for rate, want := range map[uint64]string{24_000_000: "1 ns", 8_000_000: "1 ns", 10_000_000: "100 ns", 1_000_000: "1 us", 50_000: "10 us"} {
		if got, _ := (Config{Rate: rate}).vcdUnit(); got != want {
			t.Errorf("a dump at %d is in %s, want %s", rate, got, want)
		}
	}
}
