package usb

import "errors"

// ErrHotplugUnsupported is returned by HotplugEvents when hotplug monitoring
// cannot be started, most often for lack of privileges. It wraps the underlying
// error.
var ErrHotplugUnsupported = errors.New("usb: hotplug unsupported (Linux: requires CAP_NET_ADMIN)")

// HotplugEventType distinguishes device arrival from removal.
type HotplugEventType int

const (
	// DeviceArrived means a device was connected.
	DeviceArrived HotplugEventType = iota
	// DeviceLeft means a device was disconnected.
	DeviceLeft
)

// String returns a human-readable name for the event type.
func (t HotplugEventType) String() string {
	switch t {
	case DeviceArrived:
		return "arrived"
	case DeviceLeft:
		return "left"
	default:
		return "unknown"
	}
}

// HotplugEvent identifies a device that arrived or was removed. It does not
// carry the device's descriptors; re-enumerate to obtain those.
type HotplugEvent struct {
	Type      HotplugEventType
	VendorID  uint16
	ProductID uint16
	Class     uint8 // bDeviceClass
	BusNum    int
	DevNum    int
	// Path is the device node path, e.g. /dev/bus/usb/001/003 on Linux. Empty on
	// macOS.
	Path string
}

// hotplugReader is a running platform hotplug source. It is created by the
// newHotplugReader package variable, which each platform sets, and delivers
// events through the onEvent callback until stopped.
type hotplugReader interface {
	Stop() error
}
