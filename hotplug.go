package usb

import "errors"

// ErrHotplugUnsupported is returned by HotplugEvents when the process may not
// receive hotplug events, such as on Linux in a sandbox that forbids joining the
// kernel's uevent netlink group, or on FreeBSD when devd is not running and
// /dev/devctl cannot be opened. It wraps the underlying error.
var ErrHotplugUnsupported = errors.New("usb: hotplug unsupported")

// HotplugEventType distinguishes device arrival, removal, and lost events.
type HotplugEventType int

const (
	// DeviceArrived means a device was connected.
	DeviceArrived HotplugEventType = iota
	// DeviceLeft means a device was disconnected.
	DeviceLeft
	// HotplugEventsLost means one or more events were dropped. It carries no
	// device; re-enumerate to learn the current set of devices.
	HotplugEventsLost
)

// String returns a human-readable name for the event type.
func (t HotplugEventType) String() string {
	switch t {
	case DeviceArrived:
		return "arrived"
	case DeviceLeft:
		return "left"
	case HotplugEventsLost:
		return "events lost"
	default:
		return "unknown"
	}
}

// HotplugEvent identifies a device that arrived or was removed, or signals lost
// events (HotplugEventsLost, with no device fields set). It does not carry the
// device's descriptors; re-enumerate to obtain those.
type HotplugEvent struct {
	Type      HotplugEventType
	VendorID  uint16
	ProductID uint16
	Class     uint8 // bDeviceClass
	BusNum    int
	DevNum    int
	// Path is the device node path, e.g. /dev/bus/usb/001/003 on Linux or
	// /dev/ugen0.3 on FreeBSD, or iokit://<locationID> on macOS.
	Path string
}

// hotplugReader is a running platform hotplug source. It is created by the
// newHotplugReader package variable, which each platform sets, and delivers
// events through the onEvent callback until stopped.
type hotplugReader interface {
	Stop() error
}
