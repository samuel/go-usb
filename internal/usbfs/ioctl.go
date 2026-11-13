//go:build linux

package usbfs

import (
	"syscall"
	"unsafe"

	_ "go4.org/unsafe/assume-no-moving-gc"
	"golang.org/x/sys/unix"
)

// ioctl issues an ioctl on fd. It is a variable so tests can substitute a fake
// that records the request number and decodes the argument struct; production
// code never reassigns it.
//
// TODO: map errnos (ENODATA, EINVAL, ENODEV, EBUSY) to typed errors.
var ioctl = func(fd int, request IoctlRequest, dataPtr unsafe.Pointer) (int, error) {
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
