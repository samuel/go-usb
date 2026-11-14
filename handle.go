package usb

import "errors"

// ErrHandleClosed is returned by DeviceHandle methods called after Close.
var ErrHandleClosed = errors.New("usb: device handle is closed")

// ErrUnsupported is returned by operations that are not available on the
// current platform.
var ErrUnsupported = errors.New("usb: not supported on this platform")

// Direction is the data-phase transfer direction of a USB transfer.
type Direction int

const (
	// DirectionOut is host-to-device.
	DirectionOut Direction = 0x00
	// DirectionIn is device-to-host.
	DirectionIn Direction = 0x80
)

// Speed is the negotiated bus speed of a device.
type Speed int

const (
	SpeedUnknown Speed = iota
	SpeedLow
	SpeedFull
	SpeedHigh
	SpeedWireless
	SpeedSuper
	SpeedSuperPlus
)

// String returns the speed's name: "low", "full", "high", "wireless",
// "super", "super+", or "unknown".
func (s Speed) String() string {
	switch s {
	case SpeedLow:
		return "low"
	case SpeedFull:
		return "full"
	case SpeedHigh:
		return "high"
	case SpeedWireless:
		return "wireless"
	case SpeedSuper:
		return "super"
	case SpeedSuperPlus:
		return "super+"
	default:
		return "unknown"
	}
}

// ConnectInfo describes a device's bus connection.
type ConnectInfo struct {
	// DevNum is the device number the kernel assigned on its bus.
	DevNum uint32
	// LowSpeed reports whether the device is operating at USB low speed.
	LowSpeed bool
}

// HubPortInfo describes a hub's downstream ports.
type HubPortInfo struct {
	// NumPorts is the number of downstream ports on the hub.
	NumPorts int
	// Ports[i] is the device number connected to downstream port i+1, or 0 if
	// the port is empty. len(Ports) == NumPorts.
	Ports []byte
}

// Capability bits reported by DeviceHandle.Capabilities. They are the Linux
// usbfs USBDEVFS_CAP_* values.
const (
	// CapZeroPacket: a transfer can end with a zero-length packet.
	CapZeroPacket uint32 = 0x01
	// CapBulkContinuation: a failed bulk transfer cancels the rest of a split
	// request.
	CapBulkContinuation uint32 = 0x02
	// CapNoPacketSizeLim: a transfer may be any length, not a multiple of the
	// endpoint's packet size.
	CapNoPacketSizeLim uint32 = 0x04
	// CapBulkScatterGather: the host controller does bulk scatter-gather.
	CapBulkScatterGather uint32 = 0x08
	// CapReapAfterDisconnect: completed transfers are reported after an
	// unplug.
	CapReapAfterDisconnect uint32 = 0x10
	// CapMmap: AllocDMABuffer is supported.
	CapMmap uint32 = 0x20
	// CapDropPrivileges: DropPrivileges is supported.
	CapDropPrivileges uint32 = 0x40
	// CapConnInfoEx: extended connection info is available.
	CapConnInfoEx uint32 = 0x80
	// CapSuspend: the device can be suspended from user space.
	CapSuspend uint32 = 0x100
)

// openConfig holds the options applied when opening a device.
type openConfig struct {
	autoDetach bool
}

// OpenOption configures Device.Open.
type OpenOption func(*openConfig)

// WithAutoDetachKernelDriver makes ClaimInterface automatically detach any
// kernel driver currently bound to the interface before claiming it. Drivers
// detached this way are reattached on Close. On macOS it captures the whole
// device; see DeviceHandle.DetachKernelDriver.
func WithAutoDetachKernelDriver() OpenOption {
	return func(c *openConfig) {
		c.autoDetach = true
	}
}
