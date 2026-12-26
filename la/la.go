// Package la captures digital signals with a logic analyzer: a Cypress FX2
// board (CY7C68013A) running sigrok's fx2lafw firmware, or a simulator.
//
// The board does one thing. Told a rate and a width, it samples its inputs and
// streams them over USB until its host stops reading. It has no trigger, no
// memory worth the name (2 kB, 85 µs at 24 MS/s) and no clock it can tell
// anyone about. Everything else is done here, on the stream: the trigger, the
// samples kept from before it, and the reduction to changes.
//
// What the stream does promise is that it has no holes. When the host falls
// behind, the board's buffer fills and the firmware stops sampling rather than
// skipping, so an overrun ends a capture and cannot corrupt one. A Capture
// says how it ended (End), and one that ended in an overrun is short, not wrong.
//
// The firmware is GPL and is not part of this package: it is read from a file,
// normally the one the sigrok-firmware-fx2lafw package installs.
package la

import (
	"errors"
	"fmt"
	"math/bits"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Config is how the inputs are sampled.
type Config struct {
	Rate uint64 // samples a second
	Wide bool   // 16 channels, two bytes a sample, rather than 8 and one
}

// The rates the board sustains. The firmware also takes 48 MS/s, which is more
// than high-speed USB carries, so it is not offered.
const (
	MinRate     = 20_000
	MaxRate     = 24_000_000
	MaxRateWide = 12_000_000
)

// Width is the bytes in a sample.
func (c Config) Width() int {
	if c.Wide {
		return 2
	}
	return 1
}

// Channels is how many inputs are sampled.
func (c Config) Channels() int { return 8 * c.Width() }

// Check says whether the board can sample as c asks.
func (c Config) Check() error {
	_, err := c.start()
	return err
}

// Duration is how long n samples take, rounded to the nanosecond.
func (c Config) Duration(n uint64) time.Duration {
	return time.Duration(scale(n, 1_000_000_000, c.Rate))
}

// Samples is how many samples d covers.
func (c Config) Samples(d time.Duration) uint64 {
	if d <= 0 {
		return 0
	}
	return scale(uint64(d), c.Rate, 1_000_000_000)
}

// scale is n*mul/div, rounded, without overflowing on the way. A result that
// does not fit saturates.
func scale(n, mul, div uint64) uint64 {
	hi, lo := bits.Mul64(n, mul)
	lo, carry := bits.Add64(lo, div/2, 0)
	hi += carry
	if hi >= div {
		return 1<<64 - 1
	}
	q, _ := bits.Div64(hi, lo, div)
	return q
}

// The start command's flags, from fx2lafw's include/command.h.
const (
	flagWide  = 1 << 5
	flag48MHz = 1 << 6

	maxDelay = 6 * 256 // clocks between samples: six delay states of 256
)

// start is the start command's argument: the flags and the clocks to wait
// between samples, high byte first.
func (c Config) start() ([3]byte, error) {
	max := uint64(MaxRate)
	if c.Wide {
		max = MaxRateWide
	}
	if c.Rate < MinRate || c.Rate > max {
		return [3]byte{}, fmt.Errorf("la: %s with %d channels: the rate is %s to %s",
			FormatRate(c.Rate), c.Channels(), FormatRate(MinRate), FormatRate(max))
	}
	var flags byte
	if c.Wide {
		flags = flagWide
	}
	for _, clk := range []struct {
		hz   uint64
		flag byte
	}{{48_000_000, flag48MHz}, {30_000_000, 0}} {
		if clk.hz%c.Rate != 0 {
			continue
		}
		// The delay's high byte is a count of states and must stay below 6.
		if d := clk.hz/c.Rate - 1; d < maxDelay {
			return [3]byte{flags | clk.flag, byte(d >> 8), byte(d)}, nil
		}
	}
	return [3]byte{}, fmt.Errorf("la: %s does not divide the board's 48 or 30 MHz clock", FormatRate(c.Rate))
}

// ParseRate reads a rate: 24M, 500k, 1000000.
func ParseRate(s string) (uint64, error) {
	num, mul := s, 1.0
	switch {
	case strings.HasSuffix(s, "M"):
		num, mul = s[:len(s)-1], 1e6
	case strings.HasSuffix(s, "k"):
		num, mul = s[:len(s)-1], 1e3
	}
	v, err := strconv.ParseFloat(num, 64)
	if err != nil || !(v > 0 && v*mul < 1e12) {
		return 0, fmt.Errorf("la: rate %q: want 24M, 500k or 1000000", s)
	}
	return uint64(v*mul + 0.5), nil
}

// FormatRate writes a rate as a person would.
func FormatRate(r uint64) string {
	switch {
	case r >= 1_000_000:
		return strconv.FormatFloat(float64(r)/1e6, 'f', -1, 64) + " MS/s"
	case r >= 1000:
		return strconv.FormatFloat(float64(r)/1e3, 'f', -1, 64) + " kS/s"
	}
	return strconv.FormatUint(r, 10) + " S/s"
}

// A Source is something that samples: the board, or the simulator.
//
// Stream samples until sink returns false, stop closes or the source fails.
// sink gets the samples in order and without holes, whole samples at a time,
// little-endian if wide, with the time they reached this program; it must not
// keep the slice. started is a time at or before the first sample was taken.
// ErrOverrun means sampling ended because the host fell behind; everything
// already given to sink is good.
type Source interface {
	Stream(cfg Config, stop <-chan struct{}, sink func(p []byte, at time.Time) bool) (started time.Time, err error)
}

// ErrOverrun is the host falling behind the board.
var ErrOverrun = errors.New("la: overrun: the host did not keep up and the board stopped sampling")

// A Trigger is a condition on one sample and the one before it: every level
// in Mask as in Level, and every edge asked for happening at that sample.
type Trigger struct {
	Mask, Level        uint16
	Rise, Fall, Either uint16
}

// ParseTrigger reads a trigger such as "0=r,1=1": channel 0 rises while
// channel 1 is high. A condition is 0, 1, r (rises), f (falls) or e (either).
func ParseTrigger(s string) (*Trigger, error) {
	t := &Trigger{}
	var seen uint16
	for _, part := range strings.Split(s, ",") {
		ch, cond, ok := strings.Cut(strings.TrimSpace(part), "=")
		n, err := strconv.Atoi(ch)
		if !ok || err != nil || n < 0 || n > 15 {
			return nil, fmt.Errorf("la: trigger %q: want channel=condition, such as 0=r", part)
		}
		b := uint16(1) << n
		if seen&b != 0 {
			return nil, fmt.Errorf("la: trigger: channel %d is named twice", n)
		}
		seen |= b
		switch cond {
		case "0":
			t.Mask |= b
		case "1":
			t.Mask |= b
			t.Level |= b
		case "r":
			t.Rise |= b
		case "f":
			t.Fall |= b
		case "e":
			t.Either |= b
		default:
			return nil, fmt.Errorf("la: trigger %q: the condition is 0, 1, r, f or e", part)
		}
	}
	return t, nil
}

func (t *Trigger) channels() uint16 { return t.Mask | t.Rise | t.Fall | t.Either }

func (t *Trigger) match(prev, cur uint16) bool {
	return cur&t.Mask == t.Level &&
		^prev&cur&t.Rise == t.Rise &&
		prev&^cur&t.Fall == t.Fall &&
		(prev^cur)&t.Either == t.Either
}

// A Change is a sample that differs from the one before it: its index in the
// top 48 bits and the inputs from there on in the low 16. 48 bits of index is
// 135 days at the highest rate.
type Change uint64

func change(at uint64, v uint16) Change { return Change(at<<16 | uint64(v)) }

// At is the sample's index, counted from the start of the stream.
func (c Change) At() uint64 { return uint64(c) >> 16 }

// Bits are the inputs, channel 0 in bit 0.
func (c Change) Bits() uint16 { return uint16(c) }

// An End is why a capture ended.
type End int

const (
	Complete End = iota // it has every sample asked for
	Stopped             // the caller stopped it
	Overrun             // the host fell behind; the capture is good and short
	Full                // it reached MaxChanges; the capture is good and short
)

func (e End) String() string {
	return [...]string{"complete", "stopped", "overrun", "full"}[e]
}

// Options is what to capture.
type Options struct {
	Config
	Trigger *Trigger // nil starts at the first sample
	Pre     uint64   // samples to keep from before the trigger
	Samples uint64   // samples to keep from the trigger on; 0 is until stopped

	// MaxChanges bounds the memory, at 8 bytes a change. An input left floating
	// can change at every sample. 0 is 32 million, 256 MB.
	MaxChanges int

	// OnTrigger, if set, is called when the trigger is met, from the goroutine
	// that reads the source. It must not block.
	OnTrigger func()
}

// A Capture is a stretch of samples, held as the changes in it.
type Capture struct {
	Config
	First uint64 // the index of the first sample held
	Last  uint64 // one past the index of the last
	Init  uint16 // the inputs at First

	// Changes are the samples after First that differ from their predecessor.
	Changes []Change

	Triggered bool
	Trigger   uint64 // the index of the sample that met the trigger

	End End

	// Earliest and Latest bound when sample 0 was taken, on this computer's
	// clock. The board stamps nothing, so this is what can be known: not before
	// it was told to start, and not after any of its samples arrived, less the
	// time the samples up to there took.
	Earliest, Latest time.Time

	// Drift is how much faster the board's clock runs than this computer's, in
	// parts per million, and HaveDrift whether the stream was long enough
	// (some seconds) to say.
	Drift     float64
	HaveDrift bool
}

// Len is how many samples the capture covers.
func (c *Capture) Len() uint64 { return c.Last - c.First }

// Value is the inputs at sample i, which must lie in [First, Last).
func (c *Capture) Value(i uint64) uint16 {
	n := sort.Search(len(c.Changes), func(k int) bool { return c.Changes[k].At() > i })
	if n == 0 {
		return c.Init
	}
	return c.Changes[n-1].Bits()
}

// Run captures from src until it has what o asks for, or stop closes. The error
// is for a source that failed; a capture that ended early says so in End.
func Run(src Source, o Options, stop <-chan struct{}) (*Capture, error) {
	if err := o.Check(); err != nil {
		return nil, err
	}
	if o.Trigger != nil && !o.Wide && o.Trigger.channels()>>8 != 0 {
		return nil, errors.New("la: the trigger names a channel above 7, and only 8 are sampled")
	}
	if o.MaxChanges <= 0 {
		o.MaxChanges = 32 << 20
	}
	r := &reducer{o: o, c: &Capture{Config: o.Config}, waiting: o.Trigger != nil, mark: minMark}
	clk := clock{cfg: o.Config}
	started, err := src.Stream(o.Config, stop, func(p []byte, at time.Time) bool {
		clk.add(at, r.pos+uint64(len(p)/o.Width()))
		return r.feed(p)
	})
	c := r.c
	c.Earliest, c.Latest = started, clk.latest
	c.Drift, c.HaveDrift = clk.drift()
	switch {
	case r.done:
	case errors.Is(err, ErrOverrun):
		c.End, err = Overrun, nil
	default:
		c.End = Stopped
	}
	if r.waiting {
		r.trim()
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

// minMark is the fewest changes worth trimming while waiting for a trigger.
const minMark = 1 << 16

// A reducer turns the stream into a Capture.
type reducer struct {
	o    Options
	c    *Capture
	pos  uint64 // samples seen
	cur  uint16
	end  uint64 // where the capture ends; 0 is nowhere yet
	done bool

	waiting bool // for the trigger; until it comes, only Pre samples are kept
	mark    int  // the length at which to next drop changes too old to keep
}

// feed takes the next samples and says whether it wants more.
func (r *reducer) feed(p []byte) bool {
	if r.done {
		return false
	}
	c := r.c
	n := uint64(len(p) / r.o.Width())
	i := uint64(0)
	if r.pos == 0 && n > 0 {
		r.cur = r.at(p, 0)
		c.Init = r.cur
		if !r.waiting {
			r.end = r.o.Samples
		} else if r.o.Trigger.match(r.cur, r.cur) {
			r.trigger(0)
		}
		i = 1
	}
	for ; i < n; i++ {
		// Most samples are like the last one, so that is the short path.
		v := r.at(p, i)
		if v == r.cur {
			continue
		}
		at := r.pos + i
		if r.end != 0 && at >= r.end {
			break
		}
		if len(c.Changes) >= r.o.MaxChanges {
			c.Last = at
			c.End, r.done = Full, true
			return false
		}
		c.Changes = append(c.Changes, change(at, v))
		if r.waiting {
			if r.o.Trigger.match(r.cur, v) {
				r.trigger(at)
			} else if len(c.Changes) >= r.mark || len(c.Changes) >= r.o.MaxChanges {
				c.Last = at + 1
				r.trim()
				r.mark = max(minMark, 2*len(c.Changes))
			}
		}
		r.cur = v
	}
	r.pos += n
	c.Last = r.pos
	if r.end != 0 && r.pos >= r.end {
		c.Last = r.end
		c.End, r.done = Complete, true
	}
	return !r.done
}

func (r *reducer) at(p []byte, i uint64) uint16 {
	if r.o.Wide {
		return uint16(p[2*i]) | uint16(p[2*i+1])<<8
	}
	return uint16(p[i])
}

func (r *reducer) trigger(at uint64) {
	c := r.c
	c.Last = at
	r.trim()
	r.waiting = false
	c.Triggered, c.Trigger = true, at
	if r.o.OnTrigger != nil {
		r.o.OnTrigger()
	}
	if r.o.Samples > 0 {
		r.end = at + r.o.Samples
	}
}

// trim drops what lies more than Pre samples before Last.
func (r *reducer) trim() {
	c := r.c
	if c.Last-c.First <= r.o.Pre {
		return
	}
	first := c.Last - r.o.Pre
	n := sort.Search(len(c.Changes), func(k int) bool { return c.Changes[k].At() > first })
	if n > 0 {
		c.Init = c.Changes[n-1].Bits()
		c.Changes = c.Changes[:copy(c.Changes, c.Changes[n:])]
	}
	c.First = first
}
