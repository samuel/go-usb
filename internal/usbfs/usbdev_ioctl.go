//go:build linux

package usbfs

import "unsafe"

// IoctlRequest is a USBDEVFS_* ioctl request number.
//
// A request number encodes the direction, the usbfs type 'U', the command number
// and the size of the argument struct. Both the direction encoding and the struct
// size vary by architecture, so the numbers are never hardcoded: each is computed
// with Ioctlnum from the argument's size, taken from unsafe.Sizeof of the Go
// mirror type where there is one, which keeps it correct on every GOARCH.
type IoctlRequest uint32

// usbfsDisconnectSignal mirrors the kernel struct usbdevfs_disconnectsignal. No
// method issues USBDEVFS_DISCSIGNAL; the type exists so its request number can be
// sized like every other.
type usbfsDisconnectSignal struct {
	Signr   uint32
	Context uintptr
}

// sizeof reports the size of T as a uint16, the width Ioctlnum takes. Every usbfs
// argument struct is far smaller than the 13-bit PowerPC size field's 0x2000
// limit, so the conversion never truncates.
func sizeof[T any]() uint16 { var v T; return uint16(unsafe.Sizeof(v)) }

// USBDEVFS_* request numbers, computed for the target architecture. Each trailing
// comment is the C macro from <linux/usbdevice_fs.h> it reproduces.
var (
	USBDEVFS_CONTROL          = req(true, true, 0, sizeof[usbfsCtrlTransfer]())       // _IOWR('U', 0, struct usbdevfs_ctrltransfer)
	USBDEVFS_BULK             = req(true, true, 2, sizeof[usbfsBulkTransfer]())       // _IOWR('U', 2, struct usbdevfs_bulktransfer)
	USBDEVFS_RESETEP          = req(true, false, 3, 4)                                // _IOR('U', 3, unsigned int)
	USBDEVFS_SETINTERFACE     = req(true, false, 4, sizeof[usbfsSetInterface]())      // _IOR('U', 4, struct usbdevfs_setinterface)
	USBDEVFS_SETCONFIGURATION = req(true, false, 5, 4)                                // _IOR('U', 5, unsigned int)
	USBDEVFS_GETDRIVER        = req(false, true, 8, sizeof[getDriverS]())             // _IOW('U', 8, struct usbdevfs_getdriver)
	USBDEVFS_SUBMITURB        = req(true, false, 10, sizeof[URB]())                   // _IOR('U', 10, struct usbdevfs_urb)
	USBDEVFS_DISCARDURB       = req(false, false, 11, 0)                              // _IO('U', 11)
	USBDEVFS_REAPURB          = req(false, true, 12, sizeofPtr)                       // _IOW('U', 12, void *)
	USBDEVFS_REAPURBNDELAY    = req(false, true, 13, sizeofPtr)                       // _IOW('U', 13, void *)
	USBDEVFS_DISCSIGNAL       = req(true, false, 14, sizeof[usbfsDisconnectSignal]()) // _IOR('U', 14, struct usbdevfs_disconnectsignal)
	USBDEVFS_CLAIMINTERFACE   = req(true, false, 15, 4)                               // _IOR('U', 15, unsigned int)
	USBDEVFS_RELEASEINTERFACE = req(true, false, 16, 4)                               // _IOR('U', 16, unsigned int)
	USBDEVFS_CONNECTINFO      = req(false, true, 17, sizeof[usbfsConnectInfo]())      // _IOW('U', 17, struct usbdevfs_connectinfo)
	USBDEVFS_IOCTL            = req(true, true, 18, sizeof[usbfsIoctl]())             // _IOWR('U', 18, struct usbdevfs_ioctl)
	USBDEVFS_HUB_PORTINFO     = req(true, false, 19, sizeof[usbfsHubPortInfo]())      // _IOR('U', 19, struct usbdevfs_hub_portinfo)
	USBDEVFS_RESET            = req(false, false, 20, 0)                              // _IO('U', 20)
	USBDEVFS_CLEAR_HALT       = req(true, false, 21, 4)                               // _IOR('U', 21, unsigned int)
	USBDEVFS_DISCONNECT       = req(false, false, 22, 0)                              // _IO('U', 22)
	USBDEVFS_CONNECT          = req(false, false, 23, 0)                              // _IO('U', 23)
	USBDEVFS_CLAIM_PORT       = req(true, false, 24, 4)                               // _IOR('U', 24, unsigned int)
	USBDEVFS_RELEASE_PORT     = req(true, false, 25, 4)                               // _IOR('U', 25, unsigned int)
	USBDEVFS_GET_CAPABILITIES = req(true, false, 26, 4)                               // _IOR('U', 26, __u32)
	USBDEVFS_DISCONNECT_CLAIM = req(true, false, 27, sizeof[usbfsDisconnectClaim]())  // _IOR('U', 27, struct usbdevfs_disconnect_claim)
	USBDEVFS_ALLOC_STREAMS    = req(true, false, 28, streamsHeaderSize)               // _IOR('U', 28, struct usbdevfs_streams)
	USBDEVFS_FREE_STREAMS     = req(true, false, 29, streamsHeaderSize)               // _IOR('U', 29, struct usbdevfs_streams)
	USBDEVFS_DROP_PRIVILEGES  = req(false, true, 30, 4)                               // _IOW('U', 30, __u32)
	USBDEVFS_GET_SPEED        = req(false, false, 31, 0)                              // _IO('U', 31)
)

// sizeofPtr is sizeof(void *), the argument size of the REAPURB ioctls.
const sizeofPtr = uint16(unsafe.Sizeof(uintptr(0)))

// streamsHeaderSize is sizeof(struct usbdevfs_streams) without its trailing eps[]
// flexible array, the same on 32- and 64-bit.
const streamsHeaderSize = 8

func req(read, write bool, num uint8, size uint16) IoctlRequest {
	return IoctlRequest(Ioctlnum(read, write, num, size))
}
