package gen

import (
	"time"

	"github.com/trukeio/ktest/internal/tty"
)

// Open opens a generator on a serial device and starts a conversation with it.
func Open(path string, timeout time.Duration) (*Generator, error) {
	p, err := tty.Open(path)
	if err != nil {
		return nil, err
	}
	g, err := New(p, timeout)
	if err != nil {
		p.Close()
		return nil, err
	}
	return g, nil
}
