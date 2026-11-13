//go:build linux

package usbfs

import "unsafe"

// ISOPacketDesc mirrors the kernel's struct usbdevfs_iso_packet_desc. An array of
// these, one per packet, follows an isochronous URB header contiguously. The
// caller sets Length; the kernel fills in ActualLength and Status on completion.
type ISOPacketDesc struct {
	Length       uint32
	ActualLength uint32
	Status       uint32
}

// NewISOURB allocates an isochronous URB followed by n contiguous ISOPacketDescs.
// The caller sets the URB fields and each desc's Length, then submits the URB
// with SubmitURB, and must retain the returned backing slice, which the URB and
// descs point into, until the URB completes.
//
// The block is a []uint64 rather than a []byte so its base is 8-byte aligned:
// the URB has uintptr fields, and overlaying it on a byte-aligned allocation
// would be undefined behavior.
func NewISOURB(n int) (urb *URB, descs []ISOPacketDesc, backing []uint64) {
	urbSize := int(unsafe.Sizeof(URB{}))
	total := urbSize + n*int(unsafe.Sizeof(ISOPacketDesc{}))
	backing = make([]uint64, (total+7)/8)
	base := unsafe.Pointer(&backing[0])
	urb = (*URB)(base)
	if n > 0 {
		descs = unsafe.Slice((*ISOPacketDesc)(unsafe.Pointer(uintptr(base)+uintptr(urbSize))), n)
	}
	return urb, descs, backing
}
