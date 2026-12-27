//go:build linux

package main

import (
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trukeio/ktest/psu"
)

// A gate is a simulated supply's transcript that can hold the supply up in the
// middle of a command, which is a slow supply at its slowest.
type gate struct {
	mu     sync.Mutex
	held   chan struct{} // nil when open
	inside chan struct{} // told when a command is being held
}

func (g *gate) Write(p []byte) (int, error) {
	g.mu.Lock()
	held := g.held
	g.mu.Unlock()
	if held != nil {
		select {
		case g.inside <- struct{}{}:
		default:
		}
		<-held
	}
	return len(p), nil
}

func (g *gate) close() {
	g.mu.Lock()
	g.held = make(chan struct{})
	g.mu.Unlock()
}

func (g *gate) open() {
	g.mu.Lock()
	close(g.held)
	g.held = nil
	g.mu.Unlock()
}

// A cable is a listener whose connections can be cut, and which takes no new one
// until it is mended.
type cable struct {
	net.Listener
	mu    sync.Mutex
	cut   bool
	conns []net.Conn
}

func (c *cable) Accept() (net.Conn, error) {
	for {
		conn, err := c.Listener.Accept()
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		cut := c.cut
		if !cut {
			c.conns = append(c.conns, conn)
		}
		c.mu.Unlock()
		if !cut {
			return conn, nil
		}
		conn.Close()
	}
}

func (c *cable) set(cut bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cut = cut
	if cut {
		for _, conn := range c.conns {
			conn.Close()
		}
		c.conns = nil
	}
}

// supplyBench is a driver over a simulated supply of two channels, connected
// and polling too seldom to matter.
func supplyBench(t *testing.T) (*supply, *psu.Sim, *gate, *cable, chan supplyEvent) {
	t.Helper()
	g := &gate{inside: make(chan struct{}, 1)}
	sim := &psu.Sim{Model: "psusim", Transcript: g,
		Channels: []psu.SimChannel{{VMax: 30, IMax: 3, Load: 10}, {VMax: 30, IMax: 3, Load: 10}}}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := &cable{Listener: l}
	go sim.Serve(ln)
	events := make(chan supplyEvent, 256)
	s := newSupply(supplySpec{name: "psu1", addr: ln.Addr().String(), channels: 2}, time.Hour, events)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() { defer close(done); s.run(stop) }()
	t.Cleanup(func() { close(stop); <-done; ln.Close() })
	for n := 0; n < 2; {
		select {
		case e := <-events:
			if e.kind == seState {
				n++
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the supply did not connect")
		}
	}
	return s, sim, g, ln, events
}

func (s *supply) ask(ch int, what string, v float64, seq uint32) chan reply {
	c := make(chan reply, 1)
	s.cmds <- supplyCmd{op: opSet, ch: ch, what: what, value: v, seq: seq, reply: c}
	return c
}

func outputs(sim *psu.Sim) string {
	a, _ := sim.Exec("OUTP? (@1)")
	b, _ := sim.Exec("OUTP? (@2)")
	return strings.Join([]string{a, b}, " ")
}

// A write admitted before a stop, and still waiting when the stop comes, must
// not switch an output on after it.
func TestStopOvertakesWaitingWrites(t *testing.T) {
	for _, c := range []struct {
		name string
		// queue hands the driver its work while the supply is held up, and
		// returns the answers to the writes the stop overtook.
		queue func(s *supply) []chan reply
	}{
		{"one stop", func(s *supply) []chan reply {
			w := s.ask(1, "out", 1, 2)
			s.stopOutputs(3)
			return []chan reply{w}
		}},
		{"armed again between two stops", func(s *supply) []chan reply {
			s.stopOutputs(2)
			w := s.ask(2, "out", 1, 3)
			s.stopOutputs(4)
			return []chan reply{w}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, sim, g, _, _ := supplyBench(t)
			if r := <-s.ask(1, "out", 1, 0); r.err != nil {
				t.Fatal(r.err)
			}
			g.close()
			slow := s.ask(1, "v", 5, 1)
			<-g.inside // the driver is waiting on the supply
			overtaken := c.queue(s)
			g.open()
			<-slow
			for _, w := range overtaken {
				if r := <-w; r.err == nil {
					t.Error("a write the stop overtook was carried out")
				}
			}
			if on := outputs(sim); on != "0 0" {
				t.Errorf("outputs after the stop: %s, want 0 0", on)
			}
			// The supply is as usable as before.
			if r := <-s.ask(1, "out", 1, 5); r.err != nil || outputs(sim) != "1 0" {
				t.Errorf("a write after the stop: %v, outputs %s", r.err, outputs(sim))
			}
		})
	}
}

// A stop the supply could not be told of is carried out when it is back. With no
// stop, a supply that comes back is left as it is.
func TestStopOutlivesDisconnection(t *testing.T) {
	const (
		none      = iota
		asItDrops // the stop is what finds the connection gone
		whileGone // the driver knows it is gone when the stop comes
	)
	for _, c := range []struct {
		name string
		stop int
		want string
	}{
		{"no stop", none, "1 1"},
		{"a stop as the connection drops", asItDrops, "0 0"},
		{"a stop while disconnected", whileGone, "0 0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, sim, _, ln, events := supplyBench(t)
			for ch := 1; ch <= 2; ch++ {
				if r := <-s.ask(ch, "out", 1, 1); r.err != nil {
					t.Fatal(r.err)
				}
			}
			ln.set(true)
			if c.stop == asItDrops {
				s.stopOutputs(2)
			} else if r := <-s.ask(1, "v", 5, 2); r.err == nil {
				t.Fatal("a write over a cut connection was carried out")
			}
			waitSupply(t, events, func(e supplyEvent) bool { return e.kind == seDisconnected })
			if c.stop == whileGone {
				s.stopOutputs(3)
			}
			ln.set(false)
			// The readback on connecting comes after everything else done then.
			waitSupply(t, events, func(e supplyEvent) bool {
				return e.kind == seState && e.why == evConnected && e.ch == 2
			})
			if on := outputs(sim); on != c.want {
				t.Errorf("outputs when it is back: %s, want %s", on, c.want)
			}
			// It is done once: an output switched on since stays on.
			if r := <-s.ask(1, "out", 1, 4); r.err != nil || !strings.HasPrefix(outputs(sim), "1") {
				t.Errorf("a write after it: %v, outputs %s", r.err, outputs(sim))
			}
		})
	}
}

func waitSupply(t *testing.T, events chan supplyEvent, is func(supplyEvent) bool) {
	t.Helper()
	late := time.After(10 * time.Second)
	for {
		select {
		case e := <-events:
			if is(e) {
				return
			}
		case <-late:
			t.Fatal("the supply did not do it in time")
		}
	}
}
