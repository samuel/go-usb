//go:build linux

package usbfs

import (
	"testing"

	"golang.org/x/sys/unix"
)

// Only ENOBUFS, the kernel dropping uevents on a full receive buffer, reports
// an overflow.
func TestUeventRecvErrorOverflow(t *testing.T) {
	var overflows int
	r := &UeventReader{onOverflow: func() { overflows++ }}
	r.recvError(unix.EINTR)
	r.recvError(unix.EAGAIN)
	if overflows != 0 {
		t.Fatalf("overflows = %d after EINTR/EAGAIN, want 0", overflows)
	}
	r.recvError(unix.ENOBUFS)
	if overflows != 1 {
		t.Errorf("overflows = %d after ENOBUFS, want 1", overflows)
	}
	(&UeventReader{}).recvError(unix.ENOBUFS) // a nil onOverflow is fine
}
