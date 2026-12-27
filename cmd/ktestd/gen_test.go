//go:build linux

package main

import (
	"errors"
	"testing"
	"time"

	"github.com/trukeio/ktest/gen"
	"github.com/trukeio/ktest/internal/tty"
)

// genBench is a driver over a simulated generator whose output is on already,
// as a daemon that died would have left it.
func genBench(t *testing.T) (*genDriver, *gen.Sim, chan genEvent) {
	t.Helper()
	master, slave, err := tty.OpenPty()
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	if err := tty.MakeRaw(slave); err != nil {
		t.Fatal(err)
	}
	sim := gen.NewSim()
	go sim.Serve(master)
	g, err := gen.Open(slave.Name(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.SetOutput(true); err != nil {
		t.Fatal(err)
	}
	g.Close()

	events := make(chan genEvent, 64)
	d := newGenDriver(genSpec{"gen1", slave.Name()}, 50*time.Millisecond, 3*time.Second, events)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() { defer close(done); d.run(stop) }()
	t.Cleanup(func() {
		close(stop)
		<-done
		if sim.On() {
			t.Error("the output is on after the driver ended")
		}
		master.Close()
		slave.Close()
	})
	return d, sim, events
}

func nextGen(t *testing.T, events chan genEvent, kind genEventKind) genEvent {
	t.Helper()
	late := time.After(6 * time.Second)
	for {
		select {
		case e := <-events:
			if e.kind == kind {
				return e
			}
		case <-late:
			t.Fatalf("no event of kind %d", kind)
		}
	}
}

func (d *genDriver) ask(what string, v float64, seq uint32) chan reply {
	c := make(chan reply, 1)
	d.cmds <- genCmd{what: what, value: v, seq: seq, reply: c}
	return c
}

func TestGenDriver(t *testing.T) {
	t.Parallel()
	d, sim, events := genBench(t)
	if e := nextGen(t, events, geState); e.why != evConnected || e.state.On || sim.On() {
		t.Errorf("connected: %+v, sim on %v", e, sim.On())
	}
	if r := <-d.ask("freq", 10, 1); r.err != nil {
		t.Error(r.err)
	}
	if e := nextGen(t, events, geState); e.why != evApplied || e.seq != 1 || e.state.Freq != 10.058284 {
		t.Errorf("10 Hz: %+v", e)
	}
	if r := <-d.ask("freq", 40e6, 2); !errors.Is(r.err, errGenRefused) {
		t.Errorf("40 MHz: %v", r.err)
	}
	if e := nextGen(t, events, geState); e.err == nil || e.state.Freq != 10.058284 {
		t.Errorf("after the refusal: %+v", e)
	}
	if r := <-d.ask("on", 1, 3); r.err != nil || !sim.On() {
		t.Errorf("on: %v", r.err)
	}
	nextGen(t, events, geState)

	if r := <-d.ask("square", 1, 3); r.err != nil {
		t.Error(r.err)
	}
	if e := nextGen(t, events, geState); !e.state.Square || !e.state.On {
		t.Errorf("square: %+v", e)
	}
	if r := <-d.ask("wave", 2, 3); !errors.Is(r.err, errGenRefused) {
		t.Errorf("a triangle with the square output: %v", r.err)
	}
	nextGen(t, events, geState)

	// A write admitted before a stop and still waiting is not carried out, and
	// one admitted after it is.
	sim.Delay(100 * time.Millisecond)
	busy := d.ask("freq", 1000, 4)
	on := d.ask("on", 1, 5)
	d.stopOutput(6)
	after := d.ask("freq", 2000, 7)
	<-busy
	if r := <-on; !errors.Is(r.err, errGenStopped) || sim.On() {
		t.Errorf("a write behind the stop: %v, sim on %v", r.err, sim.On())
	}
	if r := <-after; r.err != nil {
		t.Errorf("a write after the stop: %v", r.err)
	}
}

// A generator that hangs with its output on is found off when it answers again,
// and stays off.
func TestGenReconnect(t *testing.T) {
	t.Parallel()
	d, sim, events := genBench(t)
	nextGen(t, events, geState)
	if r := <-d.ask("on", 1, 1); r.err != nil {
		t.Fatal(r.err)
	}
	sim.Hang(true)
	nextGen(t, events, geDisconnected)
	if r := <-d.ask("on", 1, 2); !errors.Is(r.err, errGenNotConnected) {
		t.Errorf("while gone: %v", r.err)
	}
	sim.Hang(false)
	nextGen(t, events, geConnected)
	if e := nextGen(t, events, geState); e.why != evConnected || e.state.On || sim.On() {
		t.Errorf("reconnected: %+v, sim on %v", e, sim.On())
	}
}

func TestGenLimits(t *testing.T) {
	gens := genFlags{{"gen1", "x"}}
	max := 1e6
	ok := limits{Channels: map[string]chanLimit{"gen1.out": {FreqMax: &max}}}
	if err := checkChannelLimits(ok, nil, nil, nil, nil, gens, "vcan0"); err != nil {
		t.Error(err)
	}
	for name, l := range map[string]limits{
		"a voltage on a generator":   {Channels: map[string]chanLimit{"gen1.out": {VMax: &max}}},
		"a generator that is not":    {Channels: map[string]chanLimit{"gen2.out": {FreqMax: &max}}},
		"a part a generator has not": {Channels: map[string]chanLimit{"gen1.ch1": {FreqMax: &max}}},
	} {
		if err := checkChannelLimits(l, nil, nil, nil, nil, gens, "vcan0"); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	supplies := supplyFlags{{name: "psu1", channels: 1}}
	if err := checkChannelLimits(limits{Channels: map[string]chanLimit{"psu1.ch1": {FreqMax: &max}}},
		supplies, nil, nil, nil, nil, "vcan0"); err == nil {
		t.Error("a frequency limit on a supply was taken")
	}
}
