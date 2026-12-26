// Package dmm drives a FNIRSI TMP-610S multimeter over its USB serial port, the
// CDC-ACM interface (2E3C:5740, "AT32 Virtual Com Port") its firmware V2.0.2
// presents after power-up.
//
// Like package psu, it says what the meter was told and what it answered, and
// nothing else. A reading is kept as the meter put it on its screen — the
// display text, the mode and the range — beside the number that text stands
// for, because the text is what the meter said and the number is this
// package's reading of it.
//
// The meter has one command that writes: FUNC:<mode>:RANGE <range>. It answers
// OK for some names it does not select (AUTO+ and RES_ON, see the protocol
// notes), so what a mode or range change did is read back from the next
// reading rather than taken from the OK. The factory commands — DEVICESN with
// an argument, which overwrites the serial number, and calibration — are not
// offered at all.
package dmm

import (
	"bufio"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// A Mode is one of the meter's measuring functions, numbered as the recording
// numbers them. 0 is a mode this package does not know.
type Mode int

const (
	ModeUnknown Mode = iota
	DCV
	ACV
	ACDCV
	DCI
	ACI
	ACDCI
	RES
	RESOn // resistance with the beeper; FUNC cannot select it (firmware bug)
	CAP
	DIODE
	CONT
	FREQ
	TEMP
)

// A Range is one range of a mode: its name as the meter spells it, and its
// full scale in the mode's unit, which is the value the recording and the API
// use for it. AUTO is 0 and AUTO+ is -1.
type Range struct {
	Name  string
	Value float64
}

// The two automatic ranges. AUTO+ is reported, never selected: FUNC takes it
// as AUTO (firmware bug).
var (
	Auto     = Range{"AUTO", 0}
	AutoPlus = Range{"AUTO+", -1}
)

// ModeInfo is what the package knows of a mode.
type ModeInfo struct {
	Mode Mode
	Name string // as FUNC and the readings spell it: DCV, ACDC_V, RES
	Unit string // the unit of its readings and of its ranges' values
	// Ranges are the fixed ranges, smallest first. A mode with none takes no
	// range, though FUNC still wants one written: AUTO.
	Ranges []Range
	// Settable is false for a mode FUNC answers OK to and does not select.
	Settable bool
	// AutoPlus says whether the meter has AUTO+ in this mode.
	AutoPlus bool
}

func ranges(unit string, names ...string) []Range {
	var rs []Range
	for _, n := range names {
		v, _, ok := ParseQuantity(n + unit)
		if !ok {
			panic("dmm: range " + n)
		}
		rs = append(rs, Range{Name: n + unit, Value: v})
	}
	return rs
}

var (
	voltRanges   = ranges("V", "600m", "6", "60", "600", "1000")
	acVoltRanges = ranges("V", "600m", "6", "60", "600", "750")
	ampRanges    = ranges("A", "600u", "6000u", "60m", "600m", "6", "10")
	ohmRanges    = ranges("Ω", "600", "6k", "60k", "600k", "6M", "60M")
	capRanges    = ranges("F", "60n", "600n", "6u", "60u", "600u", "6m", "60m")
)

// Modes is every mode, in the order of their numbers.
var Modes = []ModeInfo{
	{DCV, "DCV", "V", voltRanges, true, true},
	{ACV, "ACV", "V", acVoltRanges, true, true},
	{ACDCV, "ACDC_V", "V", voltRanges, true, true},
	{DCI, "DCI", "A", ampRanges, true, true},
	{ACI, "ACI", "A", ampRanges, true, true},
	{ACDCI, "ACDC_I", "A", ampRanges, true, true},
	{RES, "RES", "Ω", ohmRanges, true, false},
	{RESOn, "RES_ON", "Ω", ohmRanges, false, false},
	{CAP, "CAP", "F", capRanges, true, false},
	{DIODE, "DIODE", "V", nil, true, false},
	{CONT, "CONT", "Ω", nil, true, false},
	{FREQ, "FREQ", "Hz", nil, true, false},
	{TEMP, "TEMP", "°C", nil, true, false},
}

// Info is a mode's description; ok is false for a mode this package does not
// know.
func (m Mode) Info() (ModeInfo, bool) {
	if m < DCV || int(m) > len(Modes) {
		return ModeInfo{}, false
	}
	return Modes[m-1], true
}

func (m Mode) String() string {
	if i, ok := m.Info(); ok {
		return i.Name
	}
	return fmt.Sprintf("mode%d", int(m))
}

// ModeNamed is the mode the meter spells name; ModeUnknown for none.
func ModeNamed(name string) Mode {
	for _, i := range Modes {
		if strings.EqualFold(i.Name, name) {
			return i.Mode
		}
	}
	return ModeUnknown
}

// RangeNamed is the range of a mode the meter spells name. The meter writes Ω
// where FUNC also takes "ohm", and µ, μ or u for micro.
func (i ModeInfo) RangeNamed(name string) (Range, bool) {
	n := strings.ToUpper(normalise(name))
	switch n {
	case "AUTO":
		return Auto, true
	case "AUTO+":
		return AutoPlus, true
	}
	for _, r := range i.Ranges {
		if strings.ToUpper(normalise(r.Name)) == n {
			return r, true
		}
	}
	return Range{}, false
}

// RangeOf is the range of a mode whose value is v: 0 for AUTO, a full scale for
// a fixed range. AUTO+ (-1) is the meter's to report, never this package's to
// select.
func (i ModeInfo) RangeOf(v float64) (Range, bool) {
	if v == 0 {
		return Auto, true
	}
	for _, r := range i.Ranges {
		if math.Abs(r.Value-v) <= 1e-9*math.Abs(r.Value) {
			return r, true
		}
	}
	return Range{}, false
}

// funcName is how a range is written in FUNC: in ASCII, ohm for Ω, u for µ.
func funcName(r Range) string {
	return strings.ReplaceAll(normalise(r.Name), "Ω", "ohm")
}

func normalise(s string) string {
	s = strings.NewReplacer("µ", "u", "μ", "u", "ohm", "Ω", "OHM", "Ω", "Ohm", "Ω").Replace(s)
	return s
}

// A Reading is one DATA:LAST? answer.
type Reading struct {
	Line    string // the answer as it came
	Display string // the text on the meter's screen: -0.0009V, OLMΩ
	ModeTxt string // the mode as the meter spelt it
	RangeTx string // the range as the meter spelt it

	Mode  Mode    // ModeUnknown when the meter named one this package does not know
	Range float64 // the range's value: 0 AUTO, -1 AUTO+, else the full scale; NaN when not known

	// Over is true when the display is OL: the input is beyond the range.
	Over bool
	// Valid says whether Value holds a number: false when the reading is over
	// range or its text could not be read as a number.
	Valid bool
	Value float64 // in Unit, the SI prefix taken out
	Unit  string  // V, A, Ω, F, Hz, °C; as the display had it when it is none of those
}

// ParseReading reads a DATA:LAST? answer: <display>,<MODE>,<RANGE>.
func ParseReading(line string) (Reading, error) {
	line = strings.TrimRight(line, "\r\n")
	p := strings.Split(line, ",")
	if len(p) != 3 {
		return Reading{}, fmt.Errorf("dmm: %q is not a reading: it has %d fields, not 3", line, len(p))
	}
	r := Reading{Line: line, Display: strings.TrimSpace(p[0]), ModeTxt: strings.TrimSpace(p[1]),
		RangeTx: strings.TrimSpace(p[2]), Range: math.NaN()}
	r.Mode = ModeNamed(r.ModeTxt)
	if info, ok := r.Mode.Info(); ok {
		if rg, ok := info.RangeNamed(r.RangeTx); ok {
			r.Range = rg.Value
		}
		r.Unit = info.Unit
	}
	if rest, ok := strings.CutPrefix(r.Display, "OL"); ok {
		r.Over = true
		if r.Unit == "" {
			_, r.Unit, _ = splitUnit(rest)
		}
		return r, nil
	}
	v, unit, ok := ParseQuantity(r.Display)
	if ok {
		r.Value, r.Valid = v, true
		r.Unit = unit
	}
	return r, nil
}

// baseUnits are the units the meter shows, longest first, so that a prefix is
// what is left in front of one.
var baseUnits = []string{"°C", "°F", "℃", "℉", "Hz", "Ω", "V", "A", "F"}

// prefixes are the SI prefixes the meter shows, as powers of ten.
var prefixes = map[string]int{"": 0, "n": -9, "u": -6, "µ": -6, "μ": -6, "m": -3, "k": 3, "K": 3, "M": 6}

// splitUnit splits a unit as displayed into its prefix's power of ten and its
// base unit: "mV" is -3 and V. ok is false for a unit it does not know.
func splitUnit(u string) (exp int, base string, ok bool) {
	u = strings.ReplaceAll(u, "ohm", "Ω")
	for _, b := range baseUnits {
		if p, found := strings.CutSuffix(u, b); found {
			if s, known := prefixes[p]; known {
				switch b {
				case "℃":
					b = "°C"
				case "℉":
					b = "°F"
				}
				return s, b, true
			}
		}
	}
	return 0, u, false
}

// ParseQuantity reads a number and its unit as the meter writes them:
// "-1.57mV" is -0.00157 V. ok is false when there is no number in front, or
// the unit is not one the meter uses.
func ParseQuantity(s string) (v float64, unit string, ok bool) {
	s = strings.TrimSpace(s)
	end := 0
	for end < len(s) && (s[end] >= '0' && s[end] <= '9' || s[end] == '.' || (end == 0 && (s[end] == '-' || s[end] == '+'))) {
		end++
	}
	if _, err := strconv.ParseFloat(s[:end], 64); err != nil {
		return 0, "", false
	}
	exp, base, known := splitUnit(strings.TrimSpace(s[end:]))
	// The prefix goes in as an exponent, so that 128.05mV is 0.12805 and not
	// the product of two roundings.
	n, err := strconv.ParseFloat(fmt.Sprintf("%se%d", s[:end], exp), 64)
	if err != nil || !known {
		return n, base, false
	}
	return n, base, true
}

// FuncCommand is the FUNC command that selects a mode and one of its ranges.
// It refuses what the meter would answer OK to and not do: a mode it cannot
// select by command, AUTO+, a range the mode does not have.
func FuncCommand(m Mode, rangeValue float64) (string, error) {
	info, ok := m.Info()
	if !ok {
		return "", fmt.Errorf("dmm: no mode %d", int(m))
	}
	if !info.Settable {
		return "", fmt.Errorf("dmm: the meter answers OK to %s and selects %s instead; use the meter's own button",
			info.Name, Modes[RES-1].Name)
	}
	if rangeValue < 0 {
		return "", errors.New("dmm: the meter answers OK to AUTO+ and selects AUTO; use the meter's own button")
	}
	if len(info.Ranges) == 0 && rangeValue != 0 {
		return "", fmt.Errorf("dmm: %s has no range to choose; its range is 0, AUTO", info.Name)
	}
	r, ok := info.RangeOf(rangeValue)
	if !ok {
		var have []string
		for _, x := range info.Ranges {
			have = append(have, fmt.Sprintf("%g (%s)", x.Value, x.Name))
		}
		return "", fmt.Errorf("dmm: %s has no range of %g %s; it has 0 (AUTO), %s",
			info.Name, rangeValue, info.Unit, strings.Join(have, ", "))
	}
	return fmt.Sprintf("FUNC:%s:RANGE %s", info.Name, funcName(r)), nil
}

// A Port is the meter's serial line: one command written per write, one answer
// per line. Open gives one on a device; a test or a simulator gives any other.
type Port interface {
	Write(p []byte) (int, error)
	Read(p []byte) (int, error)
	Close() error
	SetReadDeadline(t time.Time) error
	// Flush throws away whatever the meter has sent and nobody has read.
	Flush() error
}

// ErrNoAnswer is a command the meter did not answer in time. On any screen but
// the multimeter's it answers DEVICESN? alone, so this with a serial number
// still answering means the meter has left the multimeter screen.
var ErrNoAnswer = errors.New("dmm: the meter did not answer")

// A Meter is one connection to one meter. It is not safe for concurrent use:
// a reply carries nothing that says which command it answers.
type Meter struct {
	port    Port
	r       *bufio.Reader
	timeout time.Duration
	retries int
}

// New starts a conversation on an open port: it waits the half second the
// meter needs after its port is opened, stops any streaming another program
// left running, and throws away what came before.
func New(port Port, timeout time.Duration) (*Meter, error) {
	m := &Meter{port: port, r: bufio.NewReader(port), timeout: timeout, retries: 2}
	time.Sleep(500 * time.Millisecond)
	if err := m.send("UPLOAD 0"); err != nil {
		return nil, err
	}
	time.Sleep(200 * time.Millisecond)
	if err := m.flush(); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *Meter) Close() error { return m.port.Close() }

func (m *Meter) flush() error {
	m.r.Reset(m.port)
	return m.port.Flush()
}

// send writes one command in one write: the meter takes each USB packet as a
// whole command.
func (m *Meter) send(cmd string) error {
	_, err := m.port.Write([]byte(cmd + "\r\n"))
	return err
}

// Command sends one command and returns its answer, trying again when none
// comes: the meter drops the first command or two after its port is opened.
func (m *Meter) Command(cmd string) (string, error) {
	var last error
	for try := 0; try <= m.retries; try++ {
		if err := m.flush(); err != nil {
			return "", err
		}
		if err := m.send(cmd); err != nil {
			return "", err
		}
		if err := m.port.SetReadDeadline(time.Now().Add(m.timeout)); err != nil {
			return "", err
		}
		line, err := m.r.ReadString('\n')
		if err == nil {
			if line = strings.TrimRight(line, "\r\n"); line != "" {
				return line, nil
			}
			last = ErrNoAnswer
			continue
		}
		if !isTimeout(err) {
			return "", err
		}
		last = ErrNoAnswer
	}
	return "", fmt.Errorf("%w: %s", last, cmd)
}

func isTimeout(err error) bool {
	var t interface{ Timeout() bool }
	return errors.As(err, &t) && t.Timeout()
}

// Identify is the meter's *IDN? answer: its model, TMP-610S.
func (m *Meter) Identify() (string, error) { return m.Command("*IDN?") }

// Serial is the meter's serial number. It is the one command the meter answers
// on every screen.
func (m *Meter) Serial() (string, error) { return m.Command("DEVICESN?") }

// Read is the meter's current reading.
func (m *Meter) Read() (Reading, error) {
	line, err := m.Command("DATA:LAST?")
	if err != nil {
		return Reading{}, err
	}
	return ParseReading(line)
}

// SetFunc selects a mode and a range. Its error is the meter's ERR answer, or
// a refusal of a name the meter would take and not select; check the next
// reading for what the meter holds.
func (m *Meter) SetFunc(mode Mode, rangeValue float64) error {
	cmd, err := FuncCommand(mode, rangeValue)
	if err != nil {
		return err
	}
	resp, err := m.Command(cmd)
	if err != nil {
		return err
	}
	if resp != "OK" {
		return &Refused{Command: cmd, Answer: resp}
	}
	return nil
}

// Refused is a command the meter answered with something other than OK.
type Refused struct{ Command, Answer string }

func (e *Refused) Error() string {
	return fmt.Sprintf("dmm: the meter answered %q to %q", e.Answer, e.Command)
}
