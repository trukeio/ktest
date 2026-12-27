// Package tty opens the serial lines that instruments present over USB, and the
// pseudo terminals their simulators stand on.
package tty

import (
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// A Port is a tty in raw mode: a /dev/ttyACM*, or a simulator's pty.
type Port struct{ f *os.File }

// Open opens a serial device raw: no echo, no line editing, no CR or NL
// translation. A CDC-ACM device ignores the baud rate and the line settings,
// so none are set beyond that.
func Open(path string) (*Port, error) {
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
	return &Port{f: f}, nil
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

func (p *Port) Read(b []byte) (int, error)        { return p.f.Read(b) }
func (p *Port) Write(b []byte) (int, error)       { return p.f.Write(b) }
func (p *Port) Close() error                      { return p.f.Close() }
func (p *Port) SetReadDeadline(t time.Time) error { return p.f.SetReadDeadline(t) }

// Flush throws away what has arrived and nobody has read.
func (p *Port) Flush() error {
	rc, err := p.f.SyscallConn()
	if err != nil {
		return err
	}
	var ierr error
	if err := rc.Control(func(fd uintptr) { ierr = unix.IoctlSetInt(int(fd), unix.TCFLSH, unix.TCIFLUSH) }); err != nil {
		return err
	}
	return ierr
}

// OpenPty opens a pseudo terminal's master and its slave.
func OpenPty() (master, slave *os.File, err error) {
	master, err = os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	var n uint32
	rc, err := master.SyscallConn()
	if err != nil {
		master.Close()
		return nil, nil, err
	}
	var ierr error
	if err := rc.Control(func(fd uintptr) {
		if ierr = unix.IoctlSetPointerInt(int(fd), unix.TIOCSPTLCK, 0); ierr != nil {
			return
		}
		n, ierr = unix.IoctlGetUint32(int(fd), unix.TIOCGPTN)
	}); err != nil {
		ierr = err
	}
	if ierr != nil {
		master.Close()
		return nil, nil, ierr
	}
	slave, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}
