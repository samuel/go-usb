//go:build freebsd

package ugen

import (
	"errors"
	"unsafe"

	_ "go4.org/unsafe/assume-no-moving-gc"
	"golang.org/x/sys/unix"
	"samuelks.com/usb/internal/usberr"
)

// sysIoctl issues the raw ioctl syscall. It is a variable so tests can
// substitute a fake kernel; production code never reassigns it.
var sysIoctl = func(fd int, req uintptr, arg unsafe.Pointer) error {
	// Converting to uintptr inside the Syscall call itself is an allowed
	// unsafe.Pointer use. Addresses stored inside the argument are another
	// matter; see the package documentation.
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), req, uintptr(arg)); errno != 0 {
		return errno
	}
	return nil
}

// ioctlAttempts bounds the retries of an ioctl or open the kernel refused with
// a spurious ENXIO.
const ioctlAttempts = 10

// ioctl issues a control-plane ioctl and maps its errno with Errno.
//
// These ioctls take the device's enumeration lock interruptibly, and a signal,
// such as the ones the Go runtime preempts goroutines with, makes the kernel
// return ENXIO as though the device were gone. ioctl retries while the device
// is still there, which is safe because the request did not run.
func ioctl(fd int, req uintptr, arg unsafe.Pointer) error {
	var err error
	for range ioctlAttempts {
		err = sysIoctl(fd, req, arg)
		if err == nil {
			return nil
		}
		if !connected(fd) {
			return Errno(unix.ENXIO) // whatever err the detach caused
		}
		if err != unix.ENXIO && err != unix.EINTR {
			return Errno(err)
		}
	}
	return err
}

// connected reports whether fd's device is still attached. fd must not be an
// engine's: the kernel also destroys those of an attached device. Stopping a slot
// that does not exist reaches the USB stack without taking the enumeration lock,
// and an attached device refuses it with EINVAL.
func connected(fd int) bool {
	index := uint8(maxSlots)
	return sysIoctl(fd, reqFSStop, unsafe.Pointer(&index)) == unix.EINVAL
}

// escapeToHeap makes the slices passed to it escape: the compiler cannot see
// into a function value, so it allocates their backing arrays on the heap.
// Code that stores a buffer's address in an ioctl argument calls it, since a
// stack-allocated buffer would move if the goroutine's stack grew before the
// syscall.
var escapeToHeap = func([]byte) {}

// errnoError is an errno together with the usb sentinel it maps to. It matches
// both with errors.Is.
type errnoError struct {
	errno    unix.Errno
	sentinel error
}

func (e *errnoError) Error() string   { return e.errno.Error() }
func (e *errnoError) Unwrap() []error { return []error{e.sentinel, e.errno} }

// Errno maps an errno in err to the usb sentinel it stands for, keeping the
// errno so errors.Is still matches it. Other errors, and errnos with no
// sentinel, are returned unchanged.
func Errno(err error) error {
	errno, ok := errors.AsType[unix.Errno](err)
	if !ok {
		return err
	}
	var sentinel error
	switch errno {
	case unix.ENXIO, unix.ENODEV:
		sentinel = usberr.ErrNoDevice
	case unix.ETIMEDOUT:
		sentinel = usberr.ErrTimeout
	case unix.EBUSY:
		sentinel = usberr.ErrBusy
	case unix.EACCES, unix.EPERM:
		sentinel = usberr.ErrAccess
	default:
		return err
	}
	return &errnoError{errno: errno, sentinel: sentinel}
}
