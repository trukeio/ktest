//go:build linux

package la

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// This file is the part of Linux's usbfs the board needs: control transfers,
// and a queue of bulk reads the kernel keeps full. See the kernel's
// Documentation/driver-api/usb/usb.rst and include/uapi/linux/usbdevice_fs.h.

type usbCtrl struct {
	requestType, request uint8
	value, index, length uint16
	timeout              uint32 // ms
	data                 unsafe.Pointer
}

type usbURB struct {
	kind, endpoint uint8
	status         int32
	flags          uint32
	buffer         uintptr
	length         int32
	actual         int32
	startFrame     int32
	packets        int32
	errors         int32
	signr          uint32
	context        uintptr
}

func ioc(dir, nr, size uintptr) uintptr { return dir<<30 | size<<16 | 'U'<<8 | nr }

var (
	ioctlControl   = ioc(3, 0, unsafe.Sizeof(usbCtrl{}))
	ioctlSubmit    = ioc(2, 10, unsafe.Sizeof(usbURB{}))
	ioctlDiscard   = ioc(0, 11, 0)
	ioctlReap      = ioc(1, 13, unsafe.Sizeof(uintptr(0))) // REAPURBNDELAY
	ioctlClaim     = ioc(2, 15, 4)
	ioctlRelease   = ioc(2, 16, 4)
	urbBulk        = uint8(3)
	usbVendorOut   = uint8(0x40)
	usbVendorIn    = uint8(0xc0)
	ctrlTimeoutMs  = uint32(1000)
	errURBCanceled = -int32(unix.ENOENT)
)

// usbDev is an open device node, /dev/bus/usb/BBB/DDD.
type usbDev struct{ fd int }

func openUSB(path string) (*usbDev, error) {
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return &usbDev{fd}, nil
}

func (d *usbDev) close() error { return unix.Close(d.fd) }

func (d *usbDev) ioctl(req uintptr, arg unsafe.Pointer) (int, error) {
	for {
		n, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(d.fd), req, uintptr(arg))
		if e == unix.EINTR {
			continue
		}
		if e != 0 {
			return 0, e
		}
		return int(n), nil
	}
}

// control does a vendor request; data is read into for an IN request.
func (d *usbDev) control(requestType, request uint8, value uint16, data []byte) error {
	c := usbCtrl{requestType: requestType, request: request, value: value,
		length: uint16(len(data)), timeout: ctrlTimeoutMs}
	var pin runtime.Pinner
	defer pin.Unpin()
	if len(data) > 0 {
		pin.Pin(&data[0])
		c.data = unsafe.Pointer(&data[0])
	}
	n, err := d.ioctl(ioctlControl, unsafe.Pointer(&c))
	if err != nil {
		return fmt.Errorf("usb request %#x: %w", request, err)
	}
	if n != len(data) {
		return fmt.Errorf("usb request %#x: %d bytes of %d", request, n, len(data))
	}
	return nil
}

func (d *usbDev) claim(iface uint32) error {
	_, err := d.ioctl(ioctlClaim, unsafe.Pointer(&iface))
	return err
}

func (d *usbDev) release(iface uint32) {
	d.ioctl(ioctlRelease, unsafe.Pointer(&iface))
}

// A bulkQueue is a ring of reads on one endpoint. The kernel writes to their
// descriptors and buffers between calls, so they live outside Go's heap.
type bulkQueue struct {
	d      *usbDev
	mem    []byte
	urbs   []usbURB // over the start of mem
	size   int
	next   int // the oldest read still out, which is the next to complete
	queued int
}

func (d *usbDev) newBulkQueue(endpoint uint8, count, size int) (*bulkQueue, error) {
	head := count * int(unsafe.Sizeof(usbURB{}))
	head = (head + 4095) &^ 4095
	mem, err := unix.Mmap(-1, 0, head+count*size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_ANON|unix.MAP_PRIVATE)
	if err != nil {
		return nil, err
	}
	q := &bulkQueue{d: d, mem: mem, size: size,
		urbs: unsafe.Slice((*usbURB)(unsafe.Pointer(&mem[0])), count)}
	for i := range q.urbs {
		q.urbs[i] = usbURB{kind: urbBulk, endpoint: endpoint, length: int32(size),
			buffer: uintptr(unsafe.Pointer(&mem[head+i*size]))}
	}
	for i := range q.urbs {
		if err := q.submit(i); err != nil {
			q.close()
			if errors.Is(err, unix.ENOMEM) {
				return nil, fmt.Errorf("usb: no memory for %d reads of %d kB; raise /sys/module/usbcore/parameters/usbfs_memory_mb: %w", count, size>>10, err)
			}
			return nil, err
		}
	}
	return q, nil
}

func (q *bulkQueue) submit(i int) error {
	q.urbs[i].status, q.urbs[i].actual = 0, 0
	if _, err := q.d.ioctl(ioctlSubmit, unsafe.Pointer(&q.urbs[i])); err != nil {
		return fmt.Errorf("usb: queue a read: %w", err)
	}
	q.queued++
	return nil
}

// errTimeout is a wait that ended with nothing read.
var errTimeout = errors.New("usb: timed out")

// reap waits for any read to complete and returns its index and when that was
// seen.
func (q *bulkQueue) reap(timeout time.Duration) (int, time.Time, error) {
	deadline := time.Now().Add(timeout)
	for {
		var done uintptr
		_, err := q.d.ioctl(ioctlReap, unsafe.Pointer(&done))
		at := time.Now()
		if err == nil {
			size := unsafe.Sizeof(usbURB{})
			off := done - uintptr(unsafe.Pointer(&q.urbs[0]))
			if off%size != 0 || off/size >= uintptr(len(q.urbs)) {
				return 0, at, errors.New("usb: a read completed that is not this queue's")
			}
			q.queued--
			return int(off / size), at, nil
		}
		if err != unix.EAGAIN {
			return 0, at, fmt.Errorf("usb: %w", err)
		}
		left := deadline.Sub(at)
		if left <= 0 {
			return 0, at, errTimeout
		}
		// usbfs reports a completed transfer as writable.
		fds := []unix.PollFd{{Fd: int32(q.d.fd), Events: unix.POLLOUT}}
		if _, err := unix.Poll(fds, int(left/time.Millisecond)+1); err != nil && err != unix.EINTR {
			return 0, at, fmt.Errorf("usb: %w", err)
		}
	}
}

// data is what a completed read holds.
func (q *bulkQueue) data(i int) []byte {
	off := int(q.urbs[i].buffer - uintptr(unsafe.Pointer(&q.mem[0])))
	return q.mem[off : off+int(q.urbs[i].actual)]
}

// wait waits for the next read to complete and returns its index, its data and
// when it was seen. Reads on one endpoint complete in the order they were
// queued, so long as none is taken back.
func (q *bulkQueue) wait(timeout time.Duration) (int, []byte, time.Time, error) {
	i, at, err := q.reap(timeout)
	if err != nil {
		return 0, nil, at, err
	}
	if i != q.next {
		return 0, nil, at, errors.New("usb: reads completed out of order")
	}
	q.next = (q.next + 1) % len(q.urbs)
	if st := q.urbs[i].status; st != 0 {
		return i, nil, at, fmt.Errorf("usb: read: %w", unix.Errno(-st))
	}
	return i, q.data(i), at, nil
}

// drain takes back every read still queued and returns what had arrived in
// them, in order. The queue is then empty, unless err says otherwise.
func (q *bulkQueue) drain() (got [][]byte, at time.Time, err error) {
	first, n := q.next, q.queued
	// Newest first, so that data still arriving cannot go into a later read
	// after an earlier one was taken back. They complete in that order too.
	for k := n - 1; k >= 0; k-- {
		q.d.ioctl(ioctlDiscard, unsafe.Pointer(&q.urbs[(first+k)%len(q.urbs)]))
	}
	for q.queued > 0 {
		if _, at, err = q.reap(time.Second); err != nil {
			return nil, at, err
		}
	}
	for k := range n {
		i := (first + k) % len(q.urbs)
		if st := q.urbs[i].status; st != 0 && st != errURBCanceled {
			break
		}
		if p := q.data(i); len(p) > 0 {
			got = append(got, p)
		}
	}
	return got, at, nil
}

// close takes the reads back and frees their memory. If the kernel does not
// give up every one, the memory is left mapped: it may still be written.
func (q *bulkQueue) close() error {
	if _, _, err := q.drain(); err != nil {
		return err
	}
	return unix.Munmap(q.mem)
}
