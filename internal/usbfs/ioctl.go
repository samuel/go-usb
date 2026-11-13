//go:build linux

package usbfs

import (
	"errors"
	"syscall"
	"unsafe"

	_ "go4.org/unsafe/assume-no-moving-gc"
	"golang.org/x/sys/unix"
	"samuelks.com/usb/internal/usberr"
)

// ioctl issues an ioctl on fd and maps a failure's errno with Errno.
func ioctl(fd int, request IoctlRequest, dataPtr unsafe.Pointer) (int, error) {
	r, err := sysIoctl(fd, request, dataPtr)
	return r, Errno(err)
}

// sysIoctl issues the raw ioctl syscall. It is a variable so tests can
// substitute a fake that records the request number and decodes the argument
// struct; production code never reassigns it.
var sysIoctl = func(fd int, request IoctlRequest, dataPtr unsafe.Pointer) (int, error) {
	var r uintptr
	var scErr syscall.Errno
	if dataPtr != nil {
		// Deliberately not pinned: runtime.Pinner forces the data value to
		// escape, and assume-no-moving-gc guarantees the pointer stays put.
		// https://groups.google.com/g/golang-dev/c/_r_GkDSHDeY
		r, _, scErr = unix.Syscall(
			unix.SYS_IOCTL,
			uintptr(fd),
			uintptr(uint32(request)),
			uintptr(dataPtr),
		)
	} else {
		r, _, scErr = unix.Syscall(
			unix.SYS_IOCTL,
			uintptr(fd),
			uintptr(uint32(request)),
			0,
		)
	}
	if scErr != 0 {
		return 0, scErr
	}
	return int(r), nil
}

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
	case unix.ENODEV, unix.ESHUTDOWN:
		sentinel = usberr.ErrNoDevice
	case unix.ETIMEDOUT:
		sentinel = usberr.ErrTimeout
	case unix.EBUSY:
		sentinel = usberr.ErrBusy
	case unix.EACCES, unix.EPERM:
		sentinel = usberr.ErrAccess
	case unix.EPIPE:
		sentinel = usberr.ErrTransferStall
	default:
		return err
	}
	return &errnoError{errno: errno, sentinel: sentinel}
}

// Ioctlnum computes a USBDEVFS_* request number the way the C _IO, _IOR, _IOW
// and _IOWR macros do. For example:
//
//	#define USBDEVFS_CONTROL _IOWR('U', 0, struct usbdevfs_ctrltransfer)
//
// _IOWR sets both read and write, num is 0, and size is sizeof the struct, so
// Ioctlnum(true, true, 0, 0x18) gives 0xc0185500 on a 64-bit host.
//
// The direction bits and shift come from the per-architecture encoding, so the
// result is correct on every architecture. Never hand-derive these numbers.
func Ioctlnum(read bool, write bool, num uint8, size uint16) uint32 {
	const iocUSBChar = 'U' // 0x55
	var dir uint32
	if read {
		dir |= iocRead
	}
	if write {
		dir |= iocWrite
	}
	if dir == 0 {
		dir = iocNone
	}
	return uint32(num) |
		uint32(iocUSBChar)<<8 |
		uint32(size)<<16 |
		dir<<iocDirShift
}
