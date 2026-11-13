//go:build linux

package usbfs

import (
	"testing"
	"unsafe"
)

// streamsHeader mirrors the fixed part of the kernel's struct usbdevfs_streams,
// to derive the stream ioctls' argument size independently.
type streamsHeader struct {
	NumStreams uint32
	NumEps     uint32
}

// TestIoctlNumbers verifies every USBDEVFS_* request number against an
// independently stated tuple of direction, command and argument size, for whatever
// GOARCH it runs on. It does not validate Ioctlnum's own encoding, since both
// sides go through it; TestIoctlnumEncoding covers that.
func TestIoctlNumbers(t *testing.T) {
	ptr := unsafe.Sizeof(uintptr(0)) // sizeof(void *)

	cases := []struct {
		name        string
		got         IoctlRequest
		read, write bool
		num         uint8
		size        uintptr
	}{
		// Numbers whose argument size does not depend on the word size.
		{"SETINTERFACE", USBDEVFS_SETINTERFACE, true, false, 4, unsafe.Sizeof(usbfsSetInterface{})},
		{"SETCONFIGURATION", USBDEVFS_SETCONFIGURATION, true, false, 5, 4},
		{"GETDRIVER", USBDEVFS_GETDRIVER, false, true, 8, unsafe.Sizeof(getDriverS{})},
		{"CONNECTINFO", USBDEVFS_CONNECTINFO, false, true, 17, unsafe.Sizeof(usbfsConnectInfo{})},
		{"CLAIMINTERFACE", USBDEVFS_CLAIMINTERFACE, true, false, 15, 4},
		{"RELEASEINTERFACE", USBDEVFS_RELEASEINTERFACE, true, false, 16, 4},
		{"DISCONNECT_CLAIM", USBDEVFS_DISCONNECT_CLAIM, true, false, 27, unsafe.Sizeof(usbfsDisconnectClaim{})},
		{"RESETEP", USBDEVFS_RESETEP, true, false, 3, 4},
		{"CLEAR_HALT", USBDEVFS_CLEAR_HALT, true, false, 21, 4},
		{"CLAIM_PORT", USBDEVFS_CLAIM_PORT, true, false, 24, 4},
		{"RELEASE_PORT", USBDEVFS_RELEASE_PORT, true, false, 25, 4},
		{"HUB_PORTINFO", USBDEVFS_HUB_PORTINFO, true, false, 19, unsafe.Sizeof(usbfsHubPortInfo{})},
		{"GET_CAPABILITIES", USBDEVFS_GET_CAPABILITIES, true, false, 26, 4},
		{"ALLOC_STREAMS", USBDEVFS_ALLOC_STREAMS, true, false, 28, unsafe.Sizeof(streamsHeader{})},
		{"FREE_STREAMS", USBDEVFS_FREE_STREAMS, true, false, 29, unsafe.Sizeof(streamsHeader{})},
		{"DROP_PRIVILEGES", USBDEVFS_DROP_PRIVILEGES, false, true, 30, 4},
		{"DISCARDURB", USBDEVFS_DISCARDURB, false, false, 11, 0},
		{"RESET", USBDEVFS_RESET, false, false, 20, 0},
		{"DISCONNECT", USBDEVFS_DISCONNECT, false, false, 22, 0},
		{"CONNECT", USBDEVFS_CONNECT, false, false, 23, 0},
		{"GET_SPEED", USBDEVFS_GET_SPEED, false, false, 31, 0},

		// Numbers whose argument size depends on the word size.
		{"CONTROL", USBDEVFS_CONTROL, true, true, 0, unsafe.Sizeof(usbfsCtrlTransfer{})},
		{"BULK", USBDEVFS_BULK, true, true, 2, unsafe.Sizeof(usbfsBulkTransfer{})},
		{"SUBMITURB", USBDEVFS_SUBMITURB, true, false, 10, unsafe.Sizeof(URB{})},
		{"REAPURB", USBDEVFS_REAPURB, false, true, 12, ptr},
		{"REAPURBNDELAY", USBDEVFS_REAPURBNDELAY, false, true, 13, ptr},
		{"DISCSIGNAL", USBDEVFS_DISCSIGNAL, true, false, 14, unsafe.Sizeof(usbfsDisconnectSignal{})},
		{"IOCTL", USBDEVFS_IOCTL, true, true, 18, unsafe.Sizeof(usbfsIoctl{})},
	}

	for _, c := range cases {
		want := IoctlRequest(Ioctlnum(c.read, c.write, c.num, uint16(c.size)))
		if c.got != want {
			t.Errorf("USBDEVFS_%s = %#08x, want %#08x (read=%t write=%t num=%d size=%d)",
				c.name, uint32(c.got), uint32(want), c.read, c.write, c.num, c.size)
		}
	}
}

// TestIoctlnumEncoding pins Ioctlnum's encoding against golden numbers from the
// kernel headers, one per direction. The goldens are per architecture family,
// since the PowerPC, MIPS and SPARC family uses different direction bits and size
// shift from asm-generic. Fixed sizes keep the goldens word-size independent.
func TestIoctlnumEncoding(t *testing.T) {
	cases := []struct {
		name string
		got  uint32
		want uint32
	}{
		{"_IO('U',20)", Ioctlnum(false, false, 20, 0), goldenIO},
		{"_IOR('U',4,8)", Ioctlnum(true, false, 4, 8), goldenIOR},
		{"_IOW('U',30,4)", Ioctlnum(false, true, 30, 4), goldenIOW},
		{"_IOWR('U',0,0x18)", Ioctlnum(true, true, 0, 0x18), goldenIOWR},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("Ioctlnum %s = %#08x, want %#08x", c.name, c.got, c.want)
		}
	}
}
