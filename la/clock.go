package la

import "time"

// A clock places the board's samples on this computer's clock from when they
// arrived. Data is only ever late, never early, so each arrival, less the time
// its samples took, is a time the stream cannot have started after, and the
// least of them is the best.
//
// The least is taken over a second at a time: over longer, the two clocks'
// rates differing (50 ppm is 3 ms a minute) would outweigh what it gains.
type clock struct {
	cfg    Config
	latest time.Time // the first window's least, which is Capture.Latest

	begin       time.Time // of the first window
	window      time.Time // the start of the current window
	least       time.Time // the least in it
	last        time.Time // the least of the last whole window
	lastW       time.Time // and when that window began
	haveLast    bool
	firstClosed bool
}

const (
	clockWindow = time.Second
	// minDrift is the shortest stream a drift is read from. Arrivals jitter by
	// up to some 100 µs, which over this is 20 ppm.
	minDrift = 5 * time.Second
)

// add notes that samples up to n had arrived at t.
func (c *clock) add(t time.Time, n uint64) {
	est := t.Add(-c.cfg.Duration(n))
	if c.begin.IsZero() {
		c.begin, c.window = t, t
		c.least, c.latest = est, est
		return
	}
	if t.Sub(c.window) >= clockWindow {
		c.last, c.lastW, c.haveLast = c.least, c.window, true
		c.window, c.least = t, est
		c.firstClosed = true
	}
	if est.Before(c.least) {
		c.least = est
	}
	if !c.firstClosed {
		c.latest = c.least
	}
}

// drift is how much faster the samples come than their rate says, in parts per
// million of this computer's clock.
func (c *clock) drift() (ppm float64, ok bool) {
	d := c.lastW.Sub(c.begin)
	if !c.haveLast || d < minDrift {
		return 0, false
	}
	return -float64(c.last.Sub(c.latest)) / float64(d) * 1e6, true
}
