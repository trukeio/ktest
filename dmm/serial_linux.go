//go:build linux

package dmm

import (
	"time"

	"github.com/trukeio/ktest/internal/tty"
)

// Open opens a meter on a serial device and starts a conversation with it.
func Open(path string, timeout time.Duration) (*Meter, error) {
	p, err := tty.Open(path)
	if err != nil {
		return nil, err
	}
	m, err := New(p, timeout)
	if err != nil {
		p.Close()
		return nil, err
	}
	return m, nil
}
