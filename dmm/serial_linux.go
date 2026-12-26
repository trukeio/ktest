//go:build linux

package dmm

import (
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// serial is a tty: the meter's /dev/ttyACM*, or a simulator's pty.
type serial struct{ f *os.File }

// OpenPort opens a serial device raw: no echo, no line editing, no CR or NL
// translation. The meter ignores the baud rate and the line settings, so
// none are set beyond that.
func OpenPort(path string) (Port, error) {
	// os.OpenFile puts a tty in the runtime's poller, which is what lets a read
	// have a deadline. Fd would take it out again, so the descriptor is only
	// reached through SyscallConn.
	f, err := os.OpenFile(path, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	if err := MakeRaw(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &serial{f: f}, nil
}

// Open opens a meter on a serial device and starts a conversation with it.
func Open(path string, timeout time.Duration) (*Meter, error) {
	p, err := OpenPort(path)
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

// MakeRaw puts a tty in raw mode, as cfmakeraw does.
func MakeRaw(f *os.File) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var ierr error
	err = rc.Control(func(fd uintptr) {
		t, err := unix.IoctlGetTermios(int(fd), unix.TCGETS)
		if err != nil {
			ierr = fmt.Errorf("not a serial line: %w", err)
			return
		}
		t.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON
		t.Oflag &^= unix.OPOST
		t.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
		t.Cflag &^= unix.CSIZE | unix.PARENB
		t.Cflag |= unix.CS8 | unix.CREAD | unix.CLOCAL
		t.Cc[unix.VMIN], t.Cc[unix.VTIME] = 1, 0
		ierr = unix.IoctlSetTermios(int(fd), unix.TCSETS, t)
	})
	if err != nil {
		return err
	}
	return ierr
}

func (s *serial) Read(p []byte) (int, error)        { return s.f.Read(p) }
func (s *serial) Write(p []byte) (int, error)       { return s.f.Write(p) }
func (s *serial) Close() error                      { return s.f.Close() }
func (s *serial) SetReadDeadline(t time.Time) error { return s.f.SetReadDeadline(t) }

func (s *serial) Flush() error {
	rc, err := s.f.SyscallConn()
	if err != nil {
		return err
	}
	var ierr error
	if err := rc.Control(func(fd uintptr) { ierr = unix.IoctlSetInt(int(fd), unix.TCFLSH, unix.TCIFLUSH) }); err != nil {
		return err
	}
	return ierr
}
