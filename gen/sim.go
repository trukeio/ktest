package gen

import (
	"bufio"
	"fmt"
	"io"
	"math/bits"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	simMCLK    = 75_000_000
	simVersion = Firmware
	simMaxLine = 64
	simMaxHold = 3600 // s
	micro      = 1_000_000
)

// A Sim is the generator as its serial port shows it: the protocol, the
// rounding and the refusals of firmware/ad9834/main.py, without a chip.
type Sim struct {
	// Log, if set before Serve, gets every command and answer: the simulator's
	// own account.
	Log io.Writer

	mu        sync.Mutex
	freqWord  uint64
	phaseWord uint64
	wave      Wave
	square    bool
	on        bool
	hold      time.Duration
	heard     time.Time
	hung      bool
	delay     time.Duration
}

// NewSim is a generator just powered up: a 1 kHz sine, the output off.
func NewSim() *Sim {
	s := &Sim{}
	s.Reset()
	return s
}

// Reset is a power cycle.
func (s *Sim) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.freqWord, s.phaseWord, s.wave, s.on = freqWord(1000*micro), 0, Sine, false
	s.square = false
	s.hold, s.heard = 0, time.Now()
}

// Hang makes the generator ignore every command, or answer again.
func (s *Sim) Hang(on bool) {
	s.mu.Lock()
	s.hung = on
	s.mu.Unlock()
}

// Delay makes every answer come this much late.
func (s *Sim) Delay(d time.Duration) {
	s.mu.Lock()
	s.delay = d
	s.mu.Unlock()
}

// expireLocked switches the output off when no command has come for the hold.
// The simulator reckons it when it is looked at, which is as good as a timer.
func (s *Sim) expireLocked() {
	if s.on && s.hold > 0 && time.Since(s.heard) > s.hold {
		s.on = false
	}
}

// On says whether the output is on.
func (s *Sim) On() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expireLocked()
	return s.on
}

// Serve answers commands on rw until it fails.
func (s *Sim) Serve(rw io.ReadWriter) error {
	r := bufio.NewReader(rw)
	for {
		line, long, err := readLine(r)
		if err != nil {
			return err
		}
		if !long && strings.TrimSpace(line) == "" {
			continue
		}
		s.logf("> %s\n", line)
		s.mu.Lock()
		hung, delay := s.hung, s.delay
		var ans string
		if !hung {
			s.expireLocked()
			s.heard = time.Now()
			ans = s.answerLocked(line, long)
		}
		s.mu.Unlock()
		if hung {
			continue
		}
		time.Sleep(delay)
		s.logf("< %s\n", ans)
		if _, err := io.WriteString(rw, ans+"\r\n"); err != nil {
			return err
		}
	}
}

// readLine reads up to CR or LF. Of a line that is too long it keeps the start.
func readLine(r *bufio.Reader) (line string, long bool, err error) {
	var b []byte
	for {
		c, err := r.ReadByte()
		if err != nil {
			return "", false, err
		}
		if c == '\r' || c == '\n' {
			return string(b), long, nil
		}
		if len(b) < simMaxLine {
			b = append(b, c)
		} else {
			long = true
		}
	}
}

func (s *Sim) logf(format string, a ...any) {
	if s.Log != nil {
		fmt.Fprintf(s.Log, "%s "+format, append([]any{time.Now().Format("15:04:05.000")}, a...)...)
	}
}

func (s *Sim) answerLocked(line string, long bool) string {
	if long {
		return "ERR line too long"
	}
	f := strings.Fields(strings.ToUpper(line))
	cmd, args := f[0], f[1:]
	switch cmd {
	case "*IDN?", "STATE?":
		if len(args) != 0 {
			return "ERR unexpected argument"
		}
		if cmd == "*IDN?" {
			return fmt.Sprintf("OK %s%d,%s", idnPrefix, simMCLK, simVersion)
		}
		return fmt.Sprintf("OK FREQ %s PHASE %s WAVE %s SQUARE %s OUT %s", s.freqLocked(), s.phaseLocked(), s.wave,
			onOff(s.square), onOff(s.on))
	case "FREQ", "PHASE", "WAVE", "SQUARE", "OUT", "HOLD":
	default:
		return "ERR unknown command"
	}
	if len(args) != 1 {
		return "ERR one argument expected"
	}
	arg := args[0]
	switch cmd {
	case "FREQ":
		v, ok := parseMicro(arg)
		if !ok {
			return "ERR bad number"
		}
		if v > simMCLK/2*micro || freqWord(v) < 1 {
			return "ERR frequency out of range"
		}
		s.freqWord = freqWord(v)
		return "OK " + s.freqLocked()
	case "PHASE":
		v, ok := parseMicro(arg)
		if !ok {
			return "ERR bad number"
		}
		if v >= 360*micro {
			return "ERR phase out of range"
		}
		s.phaseWord = mulDiv(v, 1<<12, 360*micro) & 0xFFF
		return "OK " + s.phaseLocked()
	case "HOLD":
		v, ok := parseMicro(arg)
		if !ok {
			return "ERR bad number"
		}
		if v > simMaxHold*micro {
			return "ERR hold out of range"
		}
		s.hold = time.Duration(v) * time.Microsecond
		return "OK " + formatMicro(v)
	case "WAVE":
		w := WaveNamed(arg)
		if w == WaveUnknown {
			return "ERR SINE or TRI expected"
		}
		if w == Triangle && s.square {
			return "ERR no triangle with the square output on"
		}
		s.wave = w
		return "OK " + arg
	}
	if arg != "ON" && arg != "OFF" {
		return "ERR ON or OFF expected"
	}
	if cmd == "SQUARE" {
		if arg == "ON" && s.wave == Triangle {
			return "ERR no square output with a triangle"
		}
		s.square = arg == "ON"
		return "OK " + arg
	}
	s.on = arg == "ON"
	return "OK " + arg
}

func onOff(on bool) string {
	if on {
		return "ON"
	}
	return "OFF"
}

func (s *Sim) freqLocked() string  { return formatMicro(mulDiv(s.freqWord, simMCLK*micro, 1<<28)) }
func (s *Sim) phaseLocked() string { return formatMicro(mulDiv(s.phaseWord, 360*micro, 1<<12)) }

// freqWord is the chip's word for a frequency in millionths of a Hz.
func freqWord(uhz uint64) uint64 { return mulDiv(uhz, 1<<28, simMCLK*micro) }

// mulDiv is a*b/c rounded to nearest, its product in 128 bits.
func mulDiv(a, b, c uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	lo, carry := bits.Add64(lo, c/2, 0)
	q, _ := bits.Div64(hi+carry, lo, c)
	return q
}

// parseMicro reads a plain decimal, of at most six decimals, in millionths.
func parseMicro(s string) (uint64, bool) {
	whole, frac, _ := strings.Cut(s, ".")
	if whole+frac == "" || strings.Trim(whole+frac, "0123456789") != "" || len(frac) > 6 {
		return 0, false
	}
	v, err := strconv.ParseUint(whole+(frac + "000000")[:6], 10, 64)
	if err != nil {
		// Digits only, so it is too large for 64 bits: out of any range.
		return 1<<63 - 1, true
	}
	return v, true
}

func formatMicro(v uint64) string { return fmt.Sprintf("%d.%06d", v/micro, v%micro) }
