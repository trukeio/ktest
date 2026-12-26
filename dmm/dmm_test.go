package dmm

import (
	"bufio"
	"errors"
	"math"
	"net"
	"strings"
	"testing"
	"time"
)

// The lines are a real TMP-610S's (firmware V2.0.2), every mode.
func TestParseReading(t *testing.T) {
	for _, c := range []struct {
		line  string
		mode  Mode
		rng   float64
		over  bool
		value float64
		unit  string
	}{
		{"-0.01mV,DCV,AUTO", DCV, 0, false, -0.00001, "V"},
		{"-0.0004V,DCV,6V", DCV, 6, false, -0.0004, "V"},
		{"-2.01mV,DCV,600mV", DCV, 0.6, false, -0.00201, "V"},
		{"128.05mV,ACDC_V,AUTO", ACDCV, 0, false, 0.12805, "V"},
		{"0.01uA,DCI,AUTO+", DCI, -1, false, 1e-8, "A"},
		{"OLMΩ,RES,AUTO", RES, 0, true, 0, "Ω"},
		{"OLkΩ,RES,6kΩ", RES, 6000, true, 0, "Ω"},
		{"4.7012kΩ,RES,6kohm", RES, 6000, false, 4701.2, "Ω"},
		{"0.03nF,CAP,AUTO", CAP, 0, false, 3e-11, "F"},
		{"0.00Hz,FREQ,AUTO", FREQ, 0, false, 0, "Hz"},
		{"OL℃,TEMP,AUTO", TEMP, 0, true, 0, "°C"},
		{"23.4℃,TEMP,AUTO", TEMP, 0, false, 23.4, "°C"},
		{"OLΩ,CONT,AUTO", CONT, 0, true, 0, "Ω"},
		{"OLV,DIODE,AUTO", DIODE, 0, true, 0, "V"},
	} {
		r, err := ParseReading(c.line + "\n")
		if err != nil {
			t.Fatalf("%q: %v", c.line, err)
		}
		if r.Mode != c.mode || r.Range != c.rng || r.Over != c.over || r.Valid == c.over || r.Unit != c.unit {
			t.Errorf("%q: mode %v range %g over %v valid %v unit %q", c.line, r.Mode, r.Range, r.Over, r.Valid, r.Unit)
		}
		if r.Valid && r.Value != c.value {
			t.Errorf("%q: value %v, want %v", c.line, r.Value, c.value)
		}
	}
	if _, err := ParseReading("TMP-610S"); err == nil {
		t.Error("an *IDN? answer read as a reading")
	}
	r, _ := ParseReading("1.0V,NEWMODE,X")
	if r.Mode != ModeUnknown || !math.IsNaN(r.Range) {
		t.Errorf("an unknown mode: %+v", r)
	}
}

func TestFuncCommand(t *testing.T) {
	for _, c := range []struct {
		m    Mode
		r    float64
		want string
	}{
		{DCV, 0, "FUNC:DCV:RANGE AUTO"},
		{DCV, 6, "FUNC:DCV:RANGE 6V"},
		{DCV, 0.6, "FUNC:DCV:RANGE 600mV"},
		{DCI, 0.006, "FUNC:DCI:RANGE 6000uA"},
		{RES, 6000, "FUNC:RES:RANGE 6kohm"},
		{CAP, 60e-9, "FUNC:CAP:RANGE 60nF"},
		{FREQ, 0, "FUNC:FREQ:RANGE AUTO"},
	} {
		got, err := FuncCommand(c.m, c.r)
		if err != nil || got != c.want {
			t.Errorf("%v %g: %q %v, want %q", c.m, c.r, got, err, c.want)
		}
	}
	// What the meter would answer OK to and not do, and what it has not got.
	for _, c := range []struct {
		m Mode
		r float64
	}{{RESOn, 0}, {DCV, -1}, {DCV, 7}, {ACV, 1000}, {FREQ, 6}, {ModeUnknown, 0}, {Mode(99), 0}} {
		if got, err := FuncCommand(c.m, c.r); err == nil {
			t.Errorf("%v %g: %q, want a refusal", c.m, c.r, got)
		}
	}
}

// pipePort is a Port over net.Pipe, which has deadlines.
type pipePort struct{ net.Conn }

func (pipePort) Flush() error { return nil }

func newSimMeter(t *testing.T) (*Meter, *Sim) {
	t.Helper()
	a, b := net.Pipe()
	sim := NewSim(DefaultInputs())
	sim.Noise = 0
	go sim.Serve(b)
	m := &Meter{port: pipePort{a}, timeout: 300 * time.Millisecond, retries: 1}
	m.r = bufio.NewReader(m.port)
	t.Cleanup(func() { a.Close(); b.Close() })
	return m, sim
}

func TestAgainstSim(t *testing.T) {
	m, sim := newSimMeter(t)
	if idn, err := m.Identify(); err != nil || idn != "TMP-610S" {
		t.Fatalf("*IDN?: %q %v", idn, err)
	}
	r, err := m.Read()
	if err != nil || r.Mode != DCV || r.Range != 0 || !r.Valid || math.Abs(r.Value-3.3) > 0.06 {
		t.Fatalf("DCV AUTO: %+v %v", r, err)
	}
	if !strings.HasSuffix(r.Display, "V") || strings.Count(r.Display, ".") != 1 {
		t.Errorf("display %q", r.Display)
	}
	if err := m.SetFunc(RES, 6000); err != nil {
		t.Fatal(err)
	}
	if r, _ = m.Read(); r.Mode != RES || r.Range != 6000 || r.Value != 4700 || r.Display != "4.7000kΩ" {
		t.Errorf("RES 6k: %+v", r)
	}
	if err := m.SetFunc(RES, 600); err != nil {
		t.Fatal(err)
	}
	if r, _ = m.Read(); !r.Over || r.Valid {
		t.Errorf("4.7 kΩ on the 600 Ω range: %+v", r)
	}
	// The meter's own refusals.
	for cmd, want := range map[string]string{
		"FUNC:XYZ:RANGE AUTO": "ERR:Invalid mode",
		"FUNC:DCV:RANGE 7V":   "ERR:Invalid range",
		"FUNC:DCV 6V":         "ERR:Invalid parameter format",
		"FUNC:":               "ERR:Command too short",
	} {
		if ans, err := m.Command(cmd); ans != want {
			t.Errorf("%s: %q %v, want %q", cmd, ans, err, want)
		}
	}

	// The firmware's prefix bug, which is why a set is read back.
	if ans, _ := m.Command("FUNC:RES_ON:RANGE AUTO"); ans != "OK" {
		t.Fatalf("RES_ON: %q", ans)
	}
	if r, _ = m.Read(); r.Mode != RES {
		t.Errorf("RES_ON selected %v; the firmware selects RES", r.Mode)
	}

	// Off the multimeter screen, only DEVICESN? is answered.
	sim.SetScreen(false)
	if _, err := m.Read(); !errors.Is(err, ErrNoAnswer) {
		t.Errorf("off screen, DATA:LAST?: %v", err)
	}
	if sn, err := m.Serial(); err != nil || sn == "" {
		t.Errorf("off screen, DEVICESN?: %q %v", sn, err)
	}
}
