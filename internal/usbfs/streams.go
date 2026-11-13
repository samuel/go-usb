//go:build linux

package usbfs

import (
	"encoding/binary"
	"fmt"
	"runtime"
	"unsafe"
)

// streamsBuffer builds a kernel struct usbdevfs_streams:
//
//	struct usbdevfs_streams { unsigned int num_streams, num_eps; unsigned char eps[]; }
//
// The kernel copies the buffer in, so its base alignment does not matter. The
// byte order is native because this is an in-memory C struct the kernel reads in
// host order, not USB wire data.
func streamsBuffer(numStreams uint32, endpoints []byte) []byte {
	buf := make([]byte, 8+len(endpoints))
	binary.NativeEndian.PutUint32(buf[0:], numStreams)
	binary.NativeEndian.PutUint32(buf[4:], uint32(len(endpoints)))
	copy(buf[8:], endpoints)
	return buf
}

// AllocStreams allocates up to numStreams bulk streams on the given endpoints and
// returns the number actually allocated, which may be fewer than requested.
func (d *DeviceDesc) AllocStreams(numStreams uint32, endpoints []byte) (int, error) {
	buf := streamsBuffer(numStreams, endpoints)
	r, err := ioctl(d.fd, USBDEVFS_ALLOC_STREAMS, unsafe.Pointer(&buf[0]))
	runtime.KeepAlive(buf)
	if err != nil {
		return 0, fmt.Errorf("usb: failed to allocate streams: %w", err)
	}
	return r, nil
}

// FreeStreams releases the bulk streams allocated on the given endpoints.
func (d *DeviceDesc) FreeStreams(endpoints []byte) error {
	buf := streamsBuffer(0, endpoints)
	_, err := ioctl(d.fd, USBDEVFS_FREE_STREAMS, unsafe.Pointer(&buf[0]))
	runtime.KeepAlive(buf)
	if err != nil {
		return fmt.Errorf("usb: failed to free streams: %w", err)
	}
	return nil
}
