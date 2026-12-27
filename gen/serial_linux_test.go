package gen

import (
	"errors"
	"math"
	"os"
	"testing"
	"time"

	"github.com/trukeio/ktest/internal/tty"
)

// simOnPty serves a simulator on a pty, whose buffers keep a late answer as a
// USB serial port does.
func simOnPty(t *testing.T) (sim *Sim, path string, master *os.File) {
	t.Helper()
	master, slave, err := tty.OpenPty()
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	if err := tty.MakeRaw(slave); err != nil {
		t.Fatal(err)
	}
	sim = NewSim()
	go sim.Serve(master)
	t.Cleanup(func() { master.Close(); slave.Close() })
	return sim, slave.Name(), master
}

func open(t *testing.T, path string) *Generator {
	t.Helper()
	g, err := Open(path, 150*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Close() })
	return g
}

func TestSettings(t *testing.T) {
	sim, path, _ := simOnPty(t)
	g := open(t, path)
	if g.Identity() != (Identity{75e6, Firmware}) {
		t.Errorf("identity %+v", g.Identity())
	}
	exercise(t, g)
	if err := g.SetOutput(true); err != nil || !sim.On() {
		t.Errorf("on: %v, sim %v", err, sim.On())
	}
	if st, err := g.State(); err != nil || !st.On {
		t.Errorf("state when on: %+v %v", st, err)
	}
	if err := g.SetOutput(false); err != nil || sim.On() {
		t.Errorf("off: %v, sim %v", err, sim.On())
	}
}

// exercise sets everything but the output.
func exercise(t *testing.T, g *Generator) {
	t.Helper()
	if hz, err := g.SetFreq(10); err != nil || hz != 10.058284 {
		t.Errorf("10 Hz: %v %v", hz, err)
	}
	if deg, err := g.SetPhase(359.99); err != nil || deg != 0 {
		t.Errorf("359.99°: %v %v", deg, err)
	}
	if deg, err := g.SetPhase(90); err != nil || deg != 90 {
		t.Errorf("90°: %v %v", deg, err)
	}
	var refused *Refused
	if err := g.SetSquare(true); err != nil {
		t.Error(err)
	}
	if st, err := g.State(); err != nil || !st.Square {
		t.Errorf("square: %+v %v", st, err)
	}
	if err := g.SetWave(Triangle); !errors.As(err, &refused) {
		t.Errorf("a triangle with the square output: %v, want a refusal", err)
	}
	if err := g.SetSquare(false); err != nil {
		t.Error(err)
	}
	if err := g.SetWave(Triangle); err != nil {
		t.Error(err)
	}
	want, err := g.State()
	if err != nil || want.Freq != 10.058284 || want.Phase != 90 || want.Wave != Triangle {
		t.Errorf("state %+v %v", want, err)
	}
	// What the generator refuses, and what is not sent at all.
	for _, hz := range []float64{0, 37500001, 1e12} {
		if _, err := g.SetFreq(hz); !errors.As(err, &refused) {
			t.Errorf("%g Hz: %v, want a refusal", hz, err)
		}
	}
	if _, err := g.SetPhase(360); !errors.As(err, &refused) {
		t.Errorf("360°: %v, want a refusal", err)
	}
	for _, hz := range []float64{-1, math.NaN(), math.Inf(1)} {
		if _, err := g.SetFreq(hz); err == nil {
			t.Errorf("%g Hz was taken", hz)
		}
	}
	if err := g.SetWave(WaveUnknown); err == nil {
		t.Error("an unknown waveform was taken")
	}
	if st, err := g.State(); err != nil || st != want {
		t.Errorf("after refusals: %+v %v, want %+v", st, err, want)
	}
}

// The output goes off by itself when nothing is heard for the hold, and stays on
// while something is.
func TestHold(t *testing.T) {
	sim, path, _ := simOnPty(t)
	g := open(t, path)
	if err := g.SetHold(200 * time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := g.SetOutput(true); err != nil {
		t.Fatal(err)
	}
	for range 6 {
		time.Sleep(50 * time.Millisecond)
		if st, err := g.State(); err != nil || !st.On {
			t.Fatalf("while heard from: %+v %v", st, err)
		}
	}
	time.Sleep(300 * time.Millisecond)
	if sim.On() {
		t.Error("the output outlived the silence")
	}
	if st, err := g.State(); err != nil || st.On {
		t.Errorf("after it: %+v %v", st, err)
	}
}

// An answer that comes after its command was given up must not be taken for
// the next command's.
func TestLateAnswer(t *testing.T) {
	sim, path, _ := simOnPty(t)
	g := open(t, path)
	sim.Delay(200 * time.Millisecond)
	if _, err := g.SetFreq(5000); !errors.Is(err, ErrNoAnswer) {
		t.Fatalf("a late answer: %v", err)
	}
	sim.Delay(0)
	if hz, err := g.SetFreq(1000); err != nil || hz != 999.961048 {
		t.Errorf("after it: %v %v", hz, err)
	}
}

func TestHang(t *testing.T) {
	sim, path, _ := simOnPty(t)
	g := open(t, path)
	sim.Hang(true)
	if err := g.SetOutput(false); !errors.Is(err, ErrNoAnswer) {
		t.Errorf("hung: %v", err)
	}
	if _, err := Open(path, 50*time.Millisecond); !errors.Is(err, ErrNoAnswer) {
		t.Errorf("opening it hung: %v", err)
	}
	sim.Hang(false)
	if _, err := g.State(); err != nil {
		t.Errorf("answering again: %v", err)
	}
}

// A line another program left half written does not spoil the first command.
func TestHalfWrittenLine(t *testing.T) {
	_, path, _ := simOnPty(t)
	p, err := tty.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if _, err := p.Write([]byte("FREQ 12")); err != nil {
		t.Fatal(err)
	}
	if st, err := open(t, path).State(); err != nil || st.Freq != 999.961048 {
		t.Errorf("%+v %v", st, err)
	}
}

func TestUnplug(t *testing.T) {
	_, path, master := simOnPty(t)
	g := open(t, path)
	master.Close()
	if _, err := g.State(); err == nil {
		t.Error("a state from a generator that is gone")
	}
}

// TestHardware runs against a real generator when KTEST_GEN names its serial
// port. It never switches the output on.
func TestHardware(t *testing.T) {
	path := os.Getenv("KTEST_GEN")
	if path == "" {
		t.Skip("KTEST_GEN is not set")
	}
	g, err := Open(path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if err := g.SetOutput(false); err != nil {
		t.Fatal(err)
	}
	exercise(t, g)
	if err := g.SetWave(Sine); err != nil {
		t.Error(err)
	}
	if _, err := g.SetPhase(0); err != nil {
		t.Error(err)
	}
	if _, err := g.SetFreq(1000); err != nil {
		t.Error(err)
	}
	st, err := g.State()
	if err != nil || st != (State{999.961048, 0, Sine, false, false}) {
		t.Errorf("left as %+v %v", st, err)
	}
}
