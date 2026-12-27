// Package gen drives an AD9834 signal generator through the Raspberry Pi Pico
// that runs firmware/ad9834, over the Pico's USB serial port.
//
// The AD9834 cannot be read back. What this package returns is what the Pico
// says it sent to the chip, which is not evidence of a signal at the output.
//
// The generator has no amplitude control.
package gen

import (
	"bufio"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// A Wave is a waveform, numbered as the recording numbers them. 0 is one this
// package does not know.
type Wave int

const (
	WaveUnknown Wave = iota
	Sine
	Triangle
)

func (w Wave) String() string {
	switch w {
	case Sine:
		return "SINE"
	case Triangle:
		return "TRI"
	}
	return fmt.Sprintf("wave%d", int(w))
}

// WaveNamed is the waveform the firmware spells name; WaveUnknown for none.
func WaveNamed(name string) Wave {
	for _, w := range []Wave{Sine, Triangle} {
		if name == w.String() {
			return w
		}
	}
	return WaveUnknown
}

// State is what the Pico last sent to the chip.
type State struct {
	Freq  float64 // Hz, as rounded to the chip's 28-bit word
	Phase float64 // degrees, as rounded to the chip's 12-bit word
	Wave  Wave
	// Square is a square wave at SIGN BIT OUT as well, while On.
	Square bool
	On     bool
}

// ParseState reads what follows OK in a STATE? answer:
// FREQ <Hz> PHASE <deg> WAVE <wave> SQUARE <state> OUT <state>.
func ParseState(s string) (State, error) {
	bad := fmt.Errorf("gen: %q is not a state", s)
	f := strings.Fields(s)
	if len(f) != 10 || f[0] != "FREQ" || f[2] != "PHASE" || f[4] != "WAVE" || f[6] != "SQUARE" || f[8] != "OUT" {
		return State{}, bad
	}
	var st State
	var err error
	if st.Freq, err = strconv.ParseFloat(f[1], 64); err != nil {
		return State{}, bad
	}
	if st.Phase, err = strconv.ParseFloat(f[3], 64); err != nil {
		return State{}, bad
	}
	if st.Wave = WaveNamed(f[5]); st.Wave == WaveUnknown || (f[7] != "ON" && f[7] != "OFF") || (f[9] != "ON" && f[9] != "OFF") {
		return State{}, bad
	}
	st.Square, st.On = f[7] == "ON", f[9] == "ON"
	return st, nil
}

// Firmware is the version of firmware/ad9834 that this package speaks to in
// full. With another, State and the newer settings may not be understood.
const Firmware = "3"

// Identity is the generator's *IDN? answer.
type Identity struct {
	MCLK    float64 // the clock the firmware reckons with, in Hz
	Version string  // the firmware's
}

const idnPrefix = "ktest,AD9834,"

func parseIdentity(s string) (Identity, error) {
	rest, ok := strings.CutPrefix(s, idnPrefix)
	clock, version, ok2 := strings.Cut(rest, ",")
	mclk, err := strconv.ParseFloat(clock, 64)
	if !ok || !ok2 || err != nil || !(mclk > 0) || math.IsInf(mclk, 0) {
		return Identity{}, fmt.Errorf("gen: %q is not an AD9834 generator's identity", s)
	}
	return Identity{MCLK: mclk, Version: version}, nil
}

// A Port is the Pico's serial line. Open gives one on a device; a test gives
// any other.
type Port interface {
	Write(p []byte) (int, error)
	Read(p []byte) (int, error)
	Close() error
	SetReadDeadline(t time.Time) error
	// Flush throws away whatever has arrived and nobody has read.
	Flush() error
}

// ErrNoAnswer is a command the generator did not answer in time. Whether it
// was carried out is not known.
var ErrNoAnswer = errors.New("gen: the generator did not answer")

// Refused is a command the generator answered with ERR. It changed nothing.
type Refused struct{ Command, Reason string }

func (e *Refused) Error() string {
	return fmt.Sprintf("gen: the generator refused %q: %s", e.Command, e.Reason)
}

// A Generator is one connection to one generator. It is not safe for
// concurrent use: an answer does not say which command it answers.
type Generator struct {
	port    Port
	r       *bufio.Reader
	timeout time.Duration
	id      Identity
	// astray is set when an answer went missing or did not fit its command.
	// The next command then first finds its place in the conversation, so that
	// a late answer is not taken for its own.
	astray bool
}

// New starts a conversation on an open port and checks that an AD9834
// generator is at its other end. It leaves the output as it finds it.
func New(port Port, timeout time.Duration) (*Generator, error) {
	g := &Generator{port: port, r: bufio.NewReader(port), timeout: timeout}
	if err := g.resync(); err != nil {
		return nil, err
	}
	return g, nil
}

func (g *Generator) Close() error { return g.port.Close() }

// Identity is what the generator said of itself when it last was asked.
func (g *Generator) Identity() Identity { return g.id }

// resync asks for the identity and discards every line before it. The question
// mark first spoils whatever another program left half written: a newline alone
// would have the generator carry it out.
func (g *Generator) resync() error {
	g.astray = true
	if err := g.send(" ?\n*IDN?"); err != nil {
		return err
	}
	for {
		line, err := g.line("*IDN?")
		if err != nil {
			return err
		}
		if s, ok := strings.CutPrefix(line, "OK "+idnPrefix); ok {
			id, err := parseIdentity(idnPrefix + s)
			if err != nil {
				return err
			}
			g.id, g.astray = id, false
			return nil
		}
	}
}

// send throws away what came before, writes one command and starts the time
// its answer has.
func (g *Generator) send(cmd string) error {
	g.r.Reset(g.port)
	if err := g.port.Flush(); err != nil {
		return err
	}
	if _, err := g.port.Write([]byte(cmd + "\n")); err != nil {
		return err
	}
	return g.port.SetReadDeadline(time.Now().Add(g.timeout))
}

func (g *Generator) line(cmd string) (string, error) {
	line, err := g.r.ReadString('\n')
	if err != nil {
		g.astray = true
		var t interface{ Timeout() bool }
		if errors.As(err, &t) && t.Timeout() {
			return "", fmt.Errorf("%w: %s", ErrNoAnswer, cmd)
		}
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// command sends one command and returns what follows OK in its answer. It does
// not try again: a caller that gets ErrNoAnswer decides that.
func (g *Generator) command(cmd string) (string, error) {
	if g.astray {
		if err := g.resync(); err != nil {
			return "", err
		}
	}
	if err := g.send(cmd); err != nil {
		return "", err
	}
	line, err := g.line(cmd)
	if err != nil {
		return "", err
	}
	if s, ok := strings.CutPrefix(line, "OK "); ok {
		return s, nil
	}
	if s, ok := strings.CutPrefix(line, "ERR "); ok {
		return "", &Refused{Command: cmd, Reason: s}
	}
	return "", g.misfit(cmd, line)
}

func (g *Generator) misfit(cmd, answer string) error {
	g.astray = true
	return fmt.Errorf("gen: %q does not answer %q", answer, cmd)
}

// State asks the generator for its state.
func (g *Generator) State() (State, error) {
	s, err := g.command("STATE?")
	if err != nil {
		return State{}, err
	}
	st, err := ParseState(s)
	if err != nil {
		g.astray = true
	}
	return st, err
}

// SetFreq sets the frequency in Hz and returns the one the chip was given: the
// nearest multiple of MCLK/2^28. The generator refuses one that rounds to 0 or
// is above half its clock. The phase is continuous across the change.
func (g *Generator) SetFreq(hz float64) (float64, error) {
	return g.setNumber("FREQ", hz, g.id.MCLK/(1<<28), 0)
}

// SetPhase sets the phase in degrees, from 0 to below 360, and returns the one
// the chip was given: the nearest multiple of 360/4096.
func (g *Generator) SetPhase(deg float64) (float64, error) {
	return g.setNumber("PHASE", deg, 360.0/(1<<12), 360)
}

// setNumber sets a value the chip holds in steps, and checks that the answer is
// within one of what was asked. A value with a period wraps round at it.
func (g *Generator) setNumber(name string, v, step, period float64) (float64, error) {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, fmt.Errorf("gen: %s cannot be %g", name, v)
	}
	cmd := fmt.Sprintf("%s %.6f", name, v)
	s, err := g.command(cmd)
	if err != nil {
		return 0, err
	}
	got, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, g.misfit(cmd, s)
	}
	off := math.Abs(got - v)
	if period > 0 {
		off = math.Min(off, period-off)
	}
	if !(off <= step) {
		return 0, g.misfit(cmd, s)
	}
	return got, nil
}

// SetHold has the generator switch its output off by itself when no command has
// come for d, so that the output does not outlive the program that drives it.
// 0 is never, as at power-up.
func (g *Generator) SetHold(d time.Duration) error {
	_, err := g.setNumber("HOLD", d.Seconds(), 1e-6, 0)
	return err
}

// SetWave selects the waveform.
func (g *Generator) SetWave(w Wave) error {
	if w != Sine && w != Triangle {
		return fmt.Errorf("gen: no waveform %d", int(w))
	}
	return g.setWord("WAVE", w.String())
}

// SetSquare adds a square wave of the same frequency at SIGN BIT OUT, or takes
// it away. It is there only while the output is on; without it the pin floats.
// The generator refuses it together with a triangle.
func (g *Generator) SetSquare(on bool) error { return g.setWord("SQUARE", onOff(on)) }

// SetOutput switches the output on or off. Off powers the chip's DAC down; an
// amplifier behind it may still hold an offset.
func (g *Generator) SetOutput(on bool) error {
	return g.setWord("OUT", onOff(on))
}

func (g *Generator) setWord(name, word string) error {
	cmd := name + " " + word
	s, err := g.command(cmd)
	if err == nil && s != word {
		err = g.misfit(cmd, s)
	}
	return err
}
