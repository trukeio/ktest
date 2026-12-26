//go:build linux

package la

import (
	"os"
	"testing"
	"time"
)

// TestBoard runs on a real board, whatever is on its inputs:
//
//	KTEST_FX2_FIRMWARE=/usr/share/sigrok-firmware/fx2lafw-cypress-fx2.fw go test -run TestBoard ./la
//
// Its captures share one opening of the board, since what one leaves behind is
// the next one's to trip over.
func TestBoard(t *testing.T) {
	fw := os.Getenv("KTEST_FX2_FIRMWARE")
	if fw == "" {
		t.Skip("KTEST_FX2_FIRMWARE is not set")
	}
	b, err := Open("", fw)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	capture := func(name string, o Options, end End, stop <-chan struct{}) *Capture {
		t.Helper()
		c, err := Run(b, o, stop)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if c.End != end {
			t.Fatalf("%s: %v, want %v", name, c.End, end)
		}
		// Samples left over from the last capture would arrive sooner than they
		// could have been taken.
		if d := c.Latest.Sub(c.Earliest); d < 0 || d > 50*time.Millisecond {
			t.Errorf("%s: sampling began within %v", name, d)
		}
		if err := b.Alive(); err != nil {
			t.Fatalf("%s: afterwards: %v", name, err)
		}
		return c
	}
	for _, cfg := range []Config{{24_000_000, false}, {MinRate, false}, {12_000_000, true}, {24_000_000, false}} {
		n := cfg.Samples(200 * time.Millisecond)
		if c := capture(FormatRate(cfg.Rate), Options{Config: cfg, Samples: n}, Complete, nil); c.Len() != n {
			t.Errorf("%d samples, want %d", c.Len(), n)
		}
	}

	stop := make(chan struct{})
	time.AfterFunc(100*time.Millisecond, func() { close(stop) })
	capture("stopped", Options{Config: Config{Rate: 1_000_000}}, Stopped, stop)

	// A sink that sleeps past every read queued: the board's buffer fills.
	cfg := Config{Rate: 24_000_000}
	var n int
	slept := false
	_, err = b.Stream(cfg, nil, func(p []byte, _ time.Time) bool {
		if n += len(p); !slept {
			slept = true
			time.Sleep(600 * time.Millisecond)
		}
		return true
	})
	count, size := queue(cfg)
	if err != ErrOverrun || n < (count-1)*size || n > (count+1)*size {
		t.Errorf("overrun: %v after %d bytes, with %d reads of %d", err, n, count, size)
	}
	capture("after an overrun", Options{Config: cfg, Samples: 1_000_000}, Complete, nil)
	if t.Failed() {
		return
	}
	if again, err := Open("", fw); err == nil {
		again.Close()
		t.Error("the board was opened twice")
	}
}
