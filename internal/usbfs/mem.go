//go:build linux

package usbfs

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// MmapBuffer maps length bytes of transfer memory from the kernel. Where the host
// controller supports it, the kernel transfers directly into such a buffer rather
// than through an internal copy. An error means the kernel cannot back the
// mapping and the caller should fall back to an ordinary buffer.
//
// The returned slice aliases off-heap memory, so the GC never moves it and never
// frees it either: release it with MunmapBuffer, passing the slice exactly as
// returned.
func (d *DeviceDesc) MmapBuffer(length int) ([]byte, error) {
	if length <= 0 {
		return nil, fmt.Errorf("usb: mmap buffer length must be positive, got %d", length)
	}
	b, err := unix.Mmap(d.fd, 0, length, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		return nil, fmt.Errorf("usb: failed to mmap %d-byte transfer buffer: %w", length, err)
	}
	return b, nil
}

// MunmapBuffer releases a buffer obtained from MmapBuffer, which must be passed
// exactly as returned, not as a sub-slice. It does not use the device fd, so it
// works after the device is closed.
func (d *DeviceDesc) MunmapBuffer(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	if err := unix.Munmap(b); err != nil {
		return fmt.Errorf("usb: failed to munmap transfer buffer: %w", err)
	}
	return nil
}
