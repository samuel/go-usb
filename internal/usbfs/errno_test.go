//go:build linux

package usbfs

import (
	"context"
	"errors"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
	"samuelks.com/usb/internal/usberr"
)

func TestErrnoSentinels(t *testing.T) {
	cases := []struct {
		errno unix.Errno
		want  error
	}{
		{unix.ENODEV, usberr.ErrNoDevice},
		{unix.ESHUTDOWN, usberr.ErrNoDevice},
		{unix.ETIMEDOUT, usberr.ErrTimeout},
		{unix.EBUSY, usberr.ErrBusy},
		{unix.EACCES, usberr.ErrAccess},
		{unix.EPERM, usberr.ErrAccess},
		{unix.EPIPE, usberr.ErrTransferStall},
	}
	for _, tc := range cases {
		err := Errno(tc.errno)
		if !errors.Is(err, tc.want) || !errors.Is(err, tc.errno) {
			t.Errorf("Errno(%v) = %v, want %v wrapping the errno", tc.errno, err, tc.want)
		}
	}
	if err := Errno(unix.EINVAL); err != unix.EINVAL { //nolint:errorlint // checks it is returned unchanged
		t.Errorf("Errno(EINVAL) = %v, want the bare errno", err)
	}
	if Errno(nil) != nil {
		t.Error("Errno(nil) != nil")
	}
}

// A failing ioctl reports the sentinel through a DeviceDesc method's wrapping.
func TestIoctlMapsErrno(t *testing.T) {
	fakeIoctl(t, func(int, IoctlRequest, unsafe.Pointer) (int, error) { return 0, unix.EBUSY })
	d := &DeviceDesc{fd: 3}
	err := d.ClaimInterface(context.Background(), 0)
	if !errors.Is(err, usberr.ErrBusy) || !errors.Is(err, unix.EBUSY) {
		t.Errorf("ClaimInterface = %v, want ErrBusy wrapping EBUSY", err)
	}
}
