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

// openConfig holds the options applied when opening a device.
type openConfig struct {
	autoDetach bool
}

// OpenOption configures Device.Open.
type OpenOption func(*openConfig)

// WithAutoDetachKernelDriver makes ClaimInterface automatically detach any
// kernel driver currently bound to the interface before claiming it. Drivers
// detached this way are reattached on Close.
func WithAutoDetachKernelDriver() OpenOption {
	return func(c *openConfig) {
		c.autoDetach = true
	}
}
