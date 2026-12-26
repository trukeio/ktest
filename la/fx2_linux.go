//go:build linux

package la

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// DefaultFirmware is where Fedora, Debian and others install the image for a
// bare FX2 board.
const DefaultFirmware = "/usr/share/sigrok-firmware/fx2lafw-cypress-fx2.fw"

// A Board is an FX2 found on the USB.
type Board struct {
	// Port is where it is plugged in, as the kernel writes it: 1-5.4. Boards
	// have no serial number, so this is what tells two apart, and it stays the
	// same when the firmware makes the board reconnect.
	Port string
	// Loaded says it is already running fx2lafw, since it was last powered.
	Loaded bool

	node string
}

const sysUSB = "/sys/bus/usb/devices"

// Find lists the FX2 boards connected, by port.
func Find() ([]Board, error) {
	dirs, err := filepath.Glob(sysUSB + "/*")
	if err != nil {
		return nil, err
	}
	var bs []Board
	for _, d := range dirs {
		if b, ok := boardAt(filepath.Base(d)); ok {
			bs = append(bs, b)
		}
	}
	sort.Slice(bs, func(i, j int) bool { return bs[i].Port < bs[j].Port })
	return bs, nil
}

// boardAt reads what is plugged in at a port. The bare chip and the firmware
// for it share an ID; the firmware is told by the names it gives itself.
func boardAt(port string) (Board, bool) {
	attr := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(sysUSB, port, name))
		return strings.TrimSpace(string(b))
	}
	if attr("idVendor") != "04b4" || attr("idProduct") != "8613" {
		return Board{}, false
	}
	bus, err1 := strconv.Atoi(attr("busnum"))
	dev, err2 := strconv.Atoi(attr("devnum"))
	if err1 != nil || err2 != nil {
		return Board{}, false
	}
	return Board{
		Port:   port,
		Loaded: attr("manufacturer") == "sigrok" && attr("product") == "fx2lafw",
		node:   fmt.Sprintf("/dev/bus/usb/%03d/%03d", bus, dev),
	}, true
}

// An FX2 is an open board. It is a Source, for one stream at a time.
type FX2 struct {
	Port     string
	Firmware string // its version, such as 1.4
	d        *usbDev
}

// Open opens the board at a port, or the only one if port is empty, first
// loading the firmware file if the board is not running it. The load is into
// RAM: it lasts until the board loses power and leaves its EEPROM alone.
func Open(port, firmware string) (*FX2, error) {
	bs, err := Find()
	if err != nil {
		return nil, err
	}
	var b *Board
	for i := range bs {
		if port == bs[i].Port || port == "" && len(bs) == 1 {
			b = &bs[i]
		}
	}
	switch {
	case b != nil:
	case len(bs) == 0:
		return nil, errors.New("la: no FX2 board found (USB ID 04b4:8613)")
	default:
		var ports []string
		for _, b := range bs {
			ports = append(ports, b.Port)
		}
		if port == "" {
			return nil, fmt.Errorf("la: several boards; name one's port: %s", strings.Join(ports, ", "))
		}
		return nil, fmt.Errorf("la: no board at port %s; there is one at %s", port, strings.Join(ports, ", "))
	}
	if !b.Loaded {
		if err := load(b, firmware); err != nil {
			return nil, fmt.Errorf("la: board at %s: %w", b.Port, err)
		}
	}
	d, err := openUSB(b.node)
	if err != nil {
		return nil, access(err)
	}
	f := &FX2{Port: b.Port, d: d}
	if err := f.init(); err != nil {
		d.close()
		return nil, fmt.Errorf("la: board at %s: %w", b.Port, err)
	}
	return f, nil
}

func access(err error) error {
	if errors.Is(err, unix.EACCES) {
		return fmt.Errorf("la: %w (a udev rule gives access: SUBSYSTEM==\"usb\", ATTR{idVendor}==\"04b4\", ATTR{idProduct}==\"8613\", MODE=\"0660\", GROUP=\"plugdev\")", err)
	}
	return fmt.Errorf("la: %w", err)
}

// fx2lafw's requests, and the chip's own for writing its RAM.
const (
	reqRAM     = 0xa0
	reqVersion = 0xb0
	reqStart   = 0xb1

	regCPUCS   = 0xe600 // bit 0 holds the processor in reset
	maxImage   = 0x4000 // 16 kB of RAM
	epData     = 0x82
	fifoBytes  = 2048
	bulkPacket = 512
)

// load puts the firmware in the board's RAM, starts it, and waits for the
// board to come back as itself.
func load(b *Board, path string) error {
	img, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("the board needs sigrok's firmware, which the sigrok-firmware-fx2lafw package installs: %w", err)
	}
	if err != nil {
		return err
	}
	if len(img) == 0 || len(img) > maxImage {
		return fmt.Errorf("%s: %d bytes is not an FX2 image", path, len(img))
	}
	d, err := openUSB(b.node)
	if err != nil {
		return access(err)
	}
	defer d.close()
	if err := d.control(usbVendorOut, reqRAM, regCPUCS, []byte{1}); err != nil {
		return fmt.Errorf("load firmware: %w", err)
	}
	for off := 0; off < len(img); off += 4096 {
		if err := d.control(usbVendorOut, reqRAM, uint16(off), img[off:min(off+4096, len(img))]); err != nil {
			return fmt.Errorf("load firmware: %w", err)
		}
	}
	// The board may drop off the bus before it acknowledges this one, so the
	// proof that it worked is that it comes back.
	startErr := d.control(usbVendorOut, reqRAM, regCPUCS, []byte{0})
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if n, ok := boardAt(b.Port); ok && n.Loaded {
			// udev sets the new node's permissions a moment after it appears.
			if unix.Access(n.node, unix.R_OK|unix.W_OK) == nil {
				*b = n
				return nil
			}
		}
	}
	if startErr != nil {
		return fmt.Errorf("start firmware: %w", startErr)
	}
	return errors.New("the board did not come back after its firmware was loaded")
}

func (f *FX2) init() error {
	if err := f.d.claim(0); err != nil {
		if errors.Is(err, unix.EBUSY) {
			return errors.New("another program is using it")
		}
		return err
	}
	var v [2]byte
	if err := f.d.control(usbVendorIn, reqVersion, 0, v[:]); err != nil {
		return err
	}
	f.Firmware = fmt.Sprintf("%d.%d", v[0], v[1])
	if v[0] != 1 {
		return fmt.Errorf("firmware %s; this driver speaks version 1", f.Firmware)
	}
	// A program that died while capturing left the board running until its
	// buffer filled. At the lowest rate that takes this long.
	time.Sleep(settle(Config{Rate: MinRate}))
	return nil
}

// settle is how long the board samples on once nobody reads: until its buffer
// is full, and a little for the firmware to notice and empty it.
func settle(c Config) time.Duration {
	return c.Duration(uint64(fifoBytes/c.Width())) + 5*time.Millisecond
}

// Alive asks the board for its version, to learn whether it is still there. It
// must not be called during a stream.
func (f *FX2) Alive() error {
	var v [2]byte
	return f.d.control(usbVendorIn, reqVersion, 0, v[:])
}

// Close gives the board up. The firmware stays loaded.
func (f *FX2) Close() error {
	f.d.release(0)
	return f.d.close()
}

// queue is how the reads are laid out: each some 10 ms of samples, and enough
// of them to ride out a program that is not scheduled for a third of a second,
// within the 16 MB the kernel allows by default.
func queue(c Config) (count, size int) {
	size = int(c.Rate) * c.Width() / 100
	size = (size + bulkPacket - 1) / bulkPacket * bulkPacket
	return 32, min(max(size, bulkPacket), 256<<10)
}

// Stream implements Source.
func (f *FX2) Stream(cfg Config, stop <-chan struct{}, sink func([]byte, time.Time) bool) (started time.Time, err error) {
	cmd, err := cfg.start()
	if err != nil {
		return time.Time{}, err
	}
	count, size := queue(cfg)
	q, err := f.d.newBulkQueue(epData, count, size)
	if err != nil {
		return time.Time{}, err
	}
	defer func() {
		// Reads the kernel kept would be the next stream's to trip over.
		if cerr := q.close(); cerr != nil && (err == nil || errors.Is(err, ErrOverrun)) {
			err = fmt.Errorf("la: %w", cerr)
		}
		time.Sleep(settle(cfg))
	}()

	started = time.Now()
	if err := f.d.control(usbVendorOut, reqStart, 0, cmd[:]); err != nil {
		return started, fmt.Errorf("la: start: %w", err)
	}

	// A read that is this late is not coming: the board has stopped.
	each := cfg.Duration(uint64(size / cfg.Width()))
	const tick = 50 * time.Millisecond
	quiet := time.Now()
	for {
		select {
		case <-stop:
			return started, nil
		default:
		}
		i, p, at, err := q.wait(tick)
		if err == errTimeout {
			if at.Sub(quiet) < each+200*time.Millisecond {
				continue
			}
			// What reached the reads still out is good, and is the end.
			got, at, err := q.drain()
			if err != nil {
				return started, fmt.Errorf("la: %w", err)
			}
			for _, p := range got {
				if !sink(p, at) {
					return started, nil
				}
			}
			return started, ErrOverrun
		}
		if err != nil {
			return started, fmt.Errorf("la: %w", err)
		}
		quiet = at
		if len(p) > 0 && !sink(p, at) {
			return started, nil
		}
		if err := q.submit(i); err != nil {
			return started, fmt.Errorf("la: %w", err)
		}
	}
}
