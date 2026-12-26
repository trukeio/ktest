package la

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// A Signal is what a simulated input carries: its level at sample n of a
// stream at a rate.
type Signal func(n, rate uint64) bool

// Square is a square wave of hz, low first.
func Square(hz uint64) Signal {
	return func(n, rate uint64) bool { return scaleDown(n, 2*hz, rate)&1 == 1 }
}

// scaleDown is n*mul/div rounded down.
func scaleDown(n, mul, div uint64) uint64 {
	return n/div*mul + n%div*mul/div
}

// UART sends text at baud, 8N1, over and over with ten idle bits between.
func UART(baud uint64, text string) Signal {
	var line []bool
	for range 10 {
		line = append(line, true)
	}
	for _, b := range []byte(text) {
		line = append(line, false)
		for i := range 8 {
			line = append(line, b>>i&1 == 1)
		}
		line = append(line, true)
	}
	return func(n, rate uint64) bool {
		return line[scaleDown(n, baud, rate)%uint64(len(line))]
	}
}

// ParseSignal reads a signal: 0, 1, square:1000, uart:115200:text,
// lin:19200:23#0102 or can:500k:123#DEADBEEF;12345678#01, whose frames are
// written as ParseCANFrame reads them.
func ParseSignal(s string) (Signal, error) {
	kind, arg, _ := strings.Cut(s, ":")
	switch kind {
	case "0", "1":
		return func(uint64, uint64) bool { return kind == "1" }, nil
	case "square":
		if hz, err := strconv.ParseUint(arg, 10, 32); err == nil && hz > 0 {
			return Square(hz), nil
		}
	case "uart":
		b, text, _ := strings.Cut(arg, ":")
		if baud, err := ParseRate(b); err == nil && baud > 0 && text != "" {
			return UART(baud, text), nil
		}
	case "lin", "can":
		return parseBus(kind, arg)
	}
	return nil, fmt.Errorf("la: signal %q: want 0, 1, square:hz, uart:baud:text, lin:baud:id#data or can:rate:id#data", s)
}

// A Sim is a simulated analyzer: the signals given, one a channel from 0, the
// other inputs low. It delivers in real time and in the board's read sizes.
type Sim struct {
	Signals []Signal

	// Fast delivers as fast as the reader takes it, stamped as if it had not.
	Fast bool
	// OverrunAt, if not zero, is the sample at which the board stops as it does
	// when the host falls behind.
	OverrunAt uint64
	// PPM is how much faster than its rate the simulated clock runs.
	PPM float64
}

// Stream implements Source.
func (s *Sim) Stream(cfg Config, stop <-chan struct{}, sink func([]byte, time.Time) bool) (time.Time, error) {
	if err := cfg.Check(); err != nil {
		return time.Time{}, err
	}
	w := cfg.Width()
	buf := make([]byte, max(int(cfg.Rate)/100, 256)*w)
	started := time.Now()
	for n := uint64(0); ; {
		p := buf
		over := false
		if left := (s.OverrunAt - n) * uint64(w); s.OverrunAt > 0 && left <= uint64(len(p)) {
			p, over = p[:left], true
		}
		for i := 0; i < len(p); i += w {
			var v uint16
			for ch, sig := range s.Signals {
				if sig(n, cfg.Rate) {
					v |= 1 << ch
				}
			}
			p[i] = byte(v)
			if w == 2 {
				p[i+1] = byte(v >> 8)
			}
			n++
		}
		at := started.Add(time.Duration(float64(cfg.Duration(n)) / (1 + s.PPM/1e6)))
		if !s.Fast {
			t := time.NewTimer(time.Until(at))
			select {
			case <-stop:
				t.Stop()
				return started, nil
			case <-t.C:
				at = time.Now()
			}
		}
		select {
		case <-stop:
			return started, nil
		default:
		}
		if len(p) > 0 && !sink(p, at) {
			return started, nil
		}
		if over {
			return started, ErrOverrun
		}
	}
}
