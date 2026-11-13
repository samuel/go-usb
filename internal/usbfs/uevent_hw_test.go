//go:build linux && usbhw

package usbfs

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

// TestUeventReaderBind brings up the real netlink uevent socket. It needs
// CAP_NET_ADMIN to bind the kernel uevent group; it skips (rather than fails)
// on EPERM so it is harmless when run unprivileged.
func TestUeventReaderBind(t *testing.T) {
	r, err := NewUeventReader(func(map[string]string) {}, nil)
	if errors.Is(err, unix.EPERM) {
		t.Skip("netlink uevent group needs CAP_NET_ADMIN")
	}
	if err != nil {
		t.Fatalf("NewUeventReader: %v", err)
	}
	if err := r.Stop(); err != nil {
		t.Errorf("Stop: %v", err)
	}
}
