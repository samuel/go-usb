//go:build linux && usbhw

package usbfs

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

// TestUeventReaderBind brings up the real netlink uevent socket. Any process
// may bind the kernel uevent group; it skips on EPERM, which a sandbox can
// cause.
func TestUeventReaderBind(t *testing.T) {
	r, err := NewUeventReader(func(map[string]string) {}, nil)
	if errors.Is(err, unix.EPERM) {
		t.Skip("binding the netlink uevent group was refused")
	}
	if err != nil {
		t.Fatalf("NewUeventReader: %v", err)
	}
	if err := r.Stop(); err != nil {
		t.Errorf("Stop: %v", err)
	}
}
