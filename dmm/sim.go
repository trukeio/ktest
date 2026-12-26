package dmm

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"time"
)

// A Sim is a TMP-610S as its serial port shows it, with a test board on its
// probes: what each mode would measure there is Inputs. It speaks what
// firmware V2.0.2 speaks, its faults included — FUNC matches names by prefix
// in table order, so AUTO+ selects AUTO and RES_ON selects RES, and both are
// answered OK — because a driver tested against a meter that did not have
// them would believe the OK.
//
// It takes a new reading 2.5 times a second, as the meter does, so a client
// polling faster sees each value repeated.
type Sim struct {
	// Inputs is what the probes are on, by mode: the true value in the mode's
	// unit; +Inf for an open input. A mode left out reads open. Noise is the
	// relative noise added to each reading.
	Inputs map[Mode]func(t time.Duration) float64
	Noise  float64
	Serial string
	// Log, if set, gets every command and answer: the simulator's own account.
	Log io.Writer

	mu      sync.Mutex
	start   time.Time
	mode    Mode
	rng     Range
	shown   string // the display text of the latest reading
	upload  bool
	offMeas bool // on a screen other than the multimeter's
}

// DefaultInputs is a 3.3 V rail with some ripple and a slow sag, a 4.7 kΩ
// resistor, a 100 nF capacitor, a 1 kHz clock, a silicon diode, and a board at
// room temperature drawing 42 mA.
func DefaultInputs() map[Mode]func(time.Duration) float64 {
	return map[Mode]func(time.Duration) float64{
		DCV:   func(t time.Duration) float64 { return 3.3 - 0.05*math.Sin(t.Seconds()/8) },
		ACV:   func(time.Duration) float64 { return 0.0123 },
		ACDCV: func(t time.Duration) float64 { return 3.3 - 0.05*math.Sin(t.Seconds()/8) },
		DCI:   func(t time.Duration) float64 { return 0.042 + 0.004*math.Sin(t.Seconds()/3) },
		ACI:   func(time.Duration) float64 { return 0.0007 },
		ACDCI: func(t time.Duration) float64 { return 0.042 + 0.004*math.Sin(t.Seconds()/3) },
		RES:   func(time.Duration) float64 { return 4700 },
		RESOn: func(time.Duration) float64 { return 4700 },
		CAP:   func(time.Duration) float64 { return 100e-9 },
		DIODE: func(time.Duration) float64 { return 0.612 },
		CONT:  func(time.Duration) float64 { return math.Inf(1) },
		FREQ:  func(time.Duration) float64 { return 1000 },
		TEMP:  func(t time.Duration) float64 { return 23.4 + 0.3*math.Sin(t.Seconds()/20) },
	}
}

// NewSim is a meter in DCV, AUTO, on the inputs given.
func NewSim(inputs map[Mode]func(time.Duration) float64) *Sim {
	s := &Sim{Inputs: inputs, Noise: 0.0005, Serial: "0000SIM000000001", start: time.Now(), mode: DCV, rng: Auto}
	s.takeLocked()
	return s
}

// SetScreen moves the meter to or from its multimeter screen. Off it, the
// meter answers DEVICESN? and nothing else, and stops streaming.
func (s *Sim) SetScreen(multimeter bool) {
	s.mu.Lock()
	s.offMeas = !multimeter
	if !multimeter {
		s.upload = false
	}
	s.mu.Unlock()
}

// Serve answers commands on rw until it fails. A command is one line: the meter
// takes one per USB packet, which a pty does not keep, and a newline does.
func (s *Sim) Serve(rw io.ReadWriter) error {
	var wmu sync.Mutex
	write := func(line string) error {
		wmu.Lock()
		defer wmu.Unlock()
		// The meter cuts an answer to 62 characters before its newline.
		if len(line) > 62 {
			line = line[:62]
		}
		_, err := io.WriteString(rw, line+"\n")
		return err
	}
	stop := make(chan struct{})
	defer close(stop)
	go s.measure(stop, write)

	r := bufio.NewReader(rw)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return err
		}
		cmd := strings.TrimRight(line, "\r\n")
		if cmd == "" {
			continue
		}
		ans, ok := s.answer(cmd)
		s.logf("> %s\n", cmd)
		if !ok {
			continue
		}
		s.logf("< %s\n", ans)
		if err := write(ans); err != nil {
			return err
		}
	}
}

func (s *Sim) logf(format string, a ...any) {
	if s.Log != nil {
		fmt.Fprintf(s.Log, "%s "+format, append([]any{time.Now().Format("15:04:05.000")}, a...)...)
	}
}

// measure takes a reading 2.5 times a second, and streams one every 160 ms
// while UPLOAD 1 is in force.
func (s *Sim) measure(stop <-chan struct{}, write func(string) error) {
	take := time.NewTicker(400 * time.Millisecond)
	defer take.Stop()
	tell := time.NewTicker(160 * time.Millisecond)
	defer tell.Stop()
	s.take()
	for {
		select {
		case <-stop:
			return
		case <-take.C:
			s.take()
		case <-tell.C:
			s.mu.Lock()
			on, line := s.upload, s.lineLocked()
			s.mu.Unlock()
			if on {
				write(line)
			}
		}
	}
}

func (s *Sim) take() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.takeLocked()
}

func (s *Sim) takeLocked() {
	v := math.Inf(1)
	if f := s.Inputs[s.mode]; f != nil {
		v = f(time.Since(s.start))
	}
	if !math.IsInf(v, 0) {
		v += v * s.Noise * rand.NormFloat64()
	}
	s.shown = s.displayLocked(v)
}

func (s *Sim) lineLocked() string {
	info, _ := s.mode.Info()
	return fmt.Sprintf("%s,%s,%s", s.shown, info.Name, s.rng.Name)
}

// displayLocked is what the screen shows for a value: in the range's prefix,
// with as many decimals as a 60 000-count meter has there, or OL.
func (s *Sim) displayLocked(v float64) string {
	info, _ := s.mode.Info()
	unit := info.Unit
	if unit == "°C" {
		unit = "℃"
	}
	if len(info.Ranges) == 0 {
		switch {
		case math.IsInf(v, 0) || (info.Mode == DIODE && v > 3) || (info.Mode == CONT && v > 600):
			return "OL" + unit
		case info.Mode == FREQ:
			return scaled(v, []Range{{"60Hz", 60}, {"600Hz", 600}, {"6kHz", 6000}, {"60kHz", 60e3}, {"600kHz", 600e3},
				{"6MHz", 6e6}, {"60MHz", 60e6}}, unit)
		case info.Mode == TEMP:
			return fmt.Sprintf("%.1f%s", v, unit)
		}
		return fmt.Sprintf("%.3f%s", v, unit)
	}
	rs := info.Ranges
	if s.rng.Value > 0 {
		r, _ := info.RangeOf(s.rng.Value)
		if math.IsInf(v, 0) || math.Abs(v) >= r.Value {
			return "OL" + prefixOf(r.Name, info.Unit) + unit
		}
		return format(v, r, unit)
	}
	for _, r := range rs {
		if math.Abs(v) < r.Value {
			return format(v, r, unit)
		}
	}
	top := rs[len(rs)-1]
	return "OL" + prefixOf(top.Name, info.Unit) + unit
}

// scaled shows v in the first of rs it fits.
func scaled(v float64, rs []Range, unit string) string {
	for _, r := range rs {
		if math.Abs(v) < r.Value {
			return format(v, r, unit)
		}
	}
	return "OL" + unit
}

// prefixOf is a range name's SI prefix: "6kΩ" is k.
func prefixOf(name, unit string) string {
	n := strings.TrimSuffix(name, unit)
	return strings.TrimLeft(n, "0123456789.")
}

func format(v float64, r Range, unit string) string {
	p := prefixOf(r.Name, unit)
	exp := prefixes[p]
	full := r.Value / math.Pow10(exp)
	dec := 4 - int(math.Floor(math.Log10(full)+1e-9))
	if dec < 0 {
		dec = 0
	}
	return fmt.Sprintf("%.*f%s%s", dec, v/math.Pow10(exp), p, unit)
}

// answer is the meter's answer to one command, and whether it gives one.
func (s *Sim) answer(cmd string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := strings.ToUpper(cmd)
	// DEVICESN? is answered on every screen; everything else only on the
	// multimeter's.
	if strings.HasPrefix(u, "DEVICESN?") {
		return s.Serial, true
	}
	if s.offMeas {
		return "", false
	}
	switch {
	case strings.HasPrefix(u, "*IDN?"):
		return "TMP-610S", true
	case strings.HasPrefix(u, "DATA:LAST?"):
		return s.lineLocked(), true
	case strings.HasPrefix(u, "UPLOAD 1"):
		s.upload = true
		return "", false
	case strings.HasPrefix(u, "UPLOAD 0"):
		s.upload = false
		return "", false
	case strings.HasPrefix(u, "FUNC"):
		return s.funcLocked(cmd), true
	}
	// DEVICESN <hex>, CAL and anything else: no answer, and nothing done.
	return "", false
}

// funcLocked is FUNC as the firmware has it, prefix matching and all.
func (s *Sim) funcLocked(cmd string) string {
	if len(cmd) < len("FUNC:") || !strings.EqualFold(cmd[:5], "FUNC:") {
		return "ERR:Invalid command format"
	}
	rest := cmd[5:]
	if rest == "" {
		return "ERR:Command too short"
	}
	modeName, arg, ok := strings.Cut(rest, ":")
	if !ok {
		return "ERR:Invalid parameter format"
	}
	rangeName, ok := strings.CutPrefix(strings.ToUpper(arg), "RANGE ")
	if !ok {
		if rangeName, ok = strings.CutPrefix(strings.ToUpper(arg), "RANG "); !ok {
			return "ERR:Invalid parameter format"
		}
	}
	rangeName = strings.TrimSpace(rangeName)
	if modeName == "" || rangeName == "" {
		return "ERR:Missing parameters"
	}
	// By prefix, in table order: the first name the sent one starts with.
	var info ModeInfo
	found := false
	for _, i := range Modes {
		if strings.HasPrefix(strings.ToUpper(modeName), i.Name) {
			info, found = i, true
			break
		}
	}
	if !found {
		return "ERR:Invalid mode"
	}
	r := Auto
	if len(info.Ranges) > 0 {
		want := strings.ToUpper(normalise(rangeName))
		found = false
		for _, c := range append([]Range{Auto}, info.Ranges...) {
			if strings.HasPrefix(want, strings.ToUpper(normalise(c.Name))) {
				r, found = c, true
				break
			}
		}
		if !found {
			return "ERR:Invalid range"
		}
	}
	s.mode, s.rng = info.Mode, r
	s.takeLocked()
	return "OK"
}

// Press is a button on the meter's front: it selects a mode and range as FUNC
// cannot, RES_ON and AUTO+ among them, without anything on the serial line.
func (s *Sim) Press(m Mode, r Range) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mode, s.rng = m, r
	s.takeLocked()
}
