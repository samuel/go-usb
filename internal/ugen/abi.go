//go:build freebsd

package ugen

import "unsafe"

//go:generate sh testdata/generate.sh

// The structs below mirror <dev/usb/usb_ioctl.h>. Every size, offset, request
// number and constant in this file is checked at compile time against the
// values in abi_golden_*_test.go, which testdata/generate.sh takes from the
// FreeBSD headers. Add new ones to testdata/abi.c and regenerate.

// DeviceInfo is struct usb_device_info.
type DeviceInfo struct {
	ProductNo   uint16
	VendorNo    uint16
	ReleaseNo   uint16
	Power       uint16 // mA, or 0 if self-powered
	Bus         uint8
	Addr        uint8 // address on the wire
	Index       uint8 // device index, the D in ugenB.D
	Class       uint8
	SubClass    uint8
	Protocol    uint8
	ConfigNo    uint8 // bConfigurationValue
	ConfigIndex uint8
	Speed       uint8 // a Speed* constant
	Mode        uint8
	NumPorts    uint8 // the kernel leaves it 0
	HubAddr     uint8
	HubIndex    uint8 // parent hub's device index, 0 for a root hub
	HubPort     uint8
	PowerMode   uint8
	Suspended   uint8
	BusType     uint16
	Reserved    [14]uint8
	Product     [128]byte
	Vendor      [128]byte
	Serial      [64]byte
	Release     [8]byte
}

// altInterface is struct usb_alt_interface.
type altInterface struct {
	InterfaceIndex uint8
	AltIndex       uint8
}

// genDescriptor is struct usb_gen_descriptor.
type genDescriptor struct {
	Data        uintptr
	LangID      uint16
	MaxLen      uint16
	ActLen      uint16
	Offset      uint16
	ConfigIndex uint8
	StringIndex uint8
	IfaceIndex  uint8
	AltifIndex  uint8
	EndptIndex  uint8
	ReportType  uint8
	Reserved    [8]uint8
}

// ctlRequest is struct usb_ctl_request, with the setup packet inline.
type ctlRequest struct {
	Data    uintptr
	Flags   uint16
	ActLen  uint16
	Addr    uint8
	Request [8]uint8
}

// fsEndpoint is struct usb_fs_endpoint, one slot of the engine's table.
type fsEndpoint struct {
	Buffers          uintptr // void **, one buffer per frame
	Lengths          uintptr // uint32_t *, one length per frame
	NumFrames        uint32
	ActualFrames     uint32
	Flags            uint16
	Timeout          uint16
	IsocTimeComplete uint16
	Status           int32 // a Status* constant
}

// fsInit is struct usb_fs_init.
type fsInit struct {
	Endpoints  uintptr // struct usb_fs_endpoint *
	EPIndexMax uint8
}

// fsOpen is struct usb_fs_open.
type fsOpen struct {
	MaxBufSize      uint32
	MaxFrames       uint32
	MaxPacketLength uint16
	DevIndex        uint8
	EPIndex         uint8
	EPNo            uint8
}

// fsOpenStream is struct usb_fs_open_stream.
type fsOpenStream struct {
	fsOpen
	StreamID uint16
}

// Direction bits and the size mask of an ioctl request, from <sys/ioccom.h>.
// They are the same on every architecture.
const (
	iocOut      = 0x40000000 // the kernel writes the argument
	iocIn       = 0x80000000 // the kernel reads the argument
	iocParmMask = 1<<13 - 1

	iocUSB = 'U' << 8
)

// ioctl request numbers. USB_FS_START, STOP, COMPLETE, and CLOSE each take a
// struct with a single uint8 ep_index.
const (
	reqDeviceEnumerate   = iocIn | 4<<16 | iocUSB | 6
	reqGetConfig         = iocOut | 4<<16 | iocUSB | 100
	reqSetConfig         = iocIn | 4<<16 | iocUSB | 101
	reqGetAltInterface   = iocIn | iocOut | (unsafe.Sizeof(altInterface{})&iocParmMask)<<16 | iocUSB | 102
	reqSetAltInterface   = iocIn | iocOut | (unsafe.Sizeof(altInterface{})&iocParmMask)<<16 | iocUSB | 103
	reqGetDeviceDesc     = iocOut | 18<<16 | iocUSB | 105
	reqGetFullDesc       = iocIn | iocOut | (unsafe.Sizeof(genDescriptor{})&iocParmMask)<<16 | iocUSB | 109
	reqDoRequest         = iocIn | iocOut | (unsafe.Sizeof(ctlRequest{})&iocParmMask)<<16 | iocUSB | 111
	reqGetDeviceInfo     = iocOut | (unsafe.Sizeof(DeviceInfo{})&iocParmMask)<<16 | iocUSB | 112
	reqGetIfaceDriver    = iocIn | iocOut | (unsafe.Sizeof(genDescriptor{})&iocParmMask)<<16 | iocUSB | 121
	reqIfaceDriverDetach = iocIn | 4<<16 | iocUSB | 125
	reqFSStart           = iocIn | 1<<16 | iocUSB | 192
	reqFSStop            = iocIn | 1<<16 | iocUSB | 193
	reqFSComplete        = iocOut | 1<<16 | iocUSB | 194
	reqFSInit            = iocIn | (unsafe.Sizeof(fsInit{})&iocParmMask)<<16 | iocUSB | 195
	reqFSOpen            = iocIn | iocOut | (unsafe.Sizeof(fsOpen{})&iocParmMask)<<16 | iocUSB | 197
	reqFSClose           = iocIn | 1<<16 | iocUSB | 198
	reqFSOpenStream      = iocIn | iocOut | (unsafe.Sizeof(fsOpenStream{})&iocParmMask)<<16 | iocUSB | 200
)

// usb_fs_endpoint flags.
const (
	fsFlagSingleShortOK = 0x0001 // a short frame ends the transfer
	fsFlagMultiShortOK  = 0x0002 // any frame may be short
)

// Device speeds, enum usb_dev_speed.
const (
	SpeedVariable = 0
	SpeedLow      = 1
	SpeedFull     = 2
	SpeedHigh     = 3
	SpeedSuper    = 4
)

// Transfer completion statuses, the usb_error_t values the backend tells
// apart.
const (
	StatusCompleted = 0
	StatusCancelled = 5
	StatusIOError   = 18
	StatusTimeout   = 20
	StatusShortXfer = 21
	StatusStalled   = 22
)

const (
	// MaxStreams is the number of usable bulk streams, USB_MAX_EP_STREAMS less
	// the reserved stream 0.
	MaxStreams = 8 - 1
	// MaxIsoFramesFS and MaxIsoFramesHS are the most packets an isochronous
	// transfer holds at up to full speed, and above.
	MaxIsoFramesFS = 120
	MaxIsoFramesHS = 8 * 120

	// maxSlots is USB_FS_XFER_MAX, the largest slot table.
	maxSlots = 126

	usbShortXferOK = 0x0004 // USB_SHORT_XFER_OK, a usb_ctl_request flag
	unconfigIndex  = 0xff   // USB_UNCONFIG_INDEX
)
