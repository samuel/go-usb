//go:build linux

package usbfs

// URB type codes (usbdevfs_urb.type).
const (
	URBTypeISO       = 0
	URBTypeInterrupt = 1
	URBTypeControl   = 2
	URBTypeBulk      = 3
)

// URB flags (usbdevfs_urb.flags).
const (
	// URBShortNotOK reports a short read (fewer bytes than requested) as an error.
	URBShortNotOK = 0x01
	// URBISOASAP schedules an isochronous URB at the next available frame
	// rather than a requested start frame. Without it, EHCI and OHCI fail every
	// later URB with -EXDEV once the stream has underrun.
	URBISOASAP = 0x02
	// URBZeroPacket appends a terminating zero-length packet on bulk OUT.
	URBZeroPacket = 0x40
)

// URB mirrors the kernel's struct usbdevfs_urb, without the trailing
// iso_frame_desc[] flexible array that only isochronous transfers use. Go's
// field alignment matches C's for these types, so the layout is correct on both
// 32- and 64-bit.
//
// Buffer holds the address of the transfer buffer and UserContext a
// caller-chosen integer id. Both are uintptr rather than Go pointers, keeping the
// layout exact and consistent with the package's no-Pinner strategy; never store
// a live Go pointer in either.
//
// The kernel keeps a submitted URB's address, and the buffer address in it,
// until the URB is reaped, and the runtime tracks neither. So the URB and its
// buffer must be heap-allocated (a goroutine stack moves when it grows) and
// referenced from Go until the reap; see the package documentation.
type URB struct {
	Type         byte
	Endpoint     byte
	Status       int32
	Flags        uint32
	Buffer       uintptr
	BufferLength int32
	ActualLength int32
	StartFrame   int32
	// NumberOfPackets is a union with the stream id in the kernel struct: the
	// packet count for an isochronous URB, the stream id for a bulk stream URB.
	NumberOfPackets int32
	ErrorCount      int32
	SignR           uint32
	UserContext     uintptr
}
