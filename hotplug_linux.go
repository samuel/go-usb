package usb

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
	"samuelks.com/usb/internal/usbfs"
)

// newHotplugReader opens the netlink uevent source and delivers each USB device
// add or remove as a HotplugEvent, and a receive-buffer overflow as
// HotplugEventsLost. Binding the socket requires CAP_NET_ADMIN; without it the
// error is ErrHotplugUnsupported.
var newHotplugReader = func(onEvent func(HotplugEvent)) (hotplugReader, error) {
	r, err := usbfs.NewUeventReader(func(m map[string]string) {
		if ev, ok := ueventToHotplugEvent(m); ok {
			onEvent(ev)
		}
	}, func() { onEvent(HotplugEvent{Type: HotplugEventsLost}) })
	if err != nil {
		return nil, hotplugError(err)
	}
	return r, nil
}

// hotplugError maps EPERM to ErrHotplugUnsupported and passes other errors
// through.
func hotplugError(err error) error {
	if errors.Is(err, unix.EPERM) {
		return fmt.Errorf("%w: %w", ErrHotplugUnsupported, err)
	}
	return err
}

// ueventToHotplugEvent maps a kernel uevent to a HotplugEvent, reporting false
// for anything that is not a USB device add or remove.
func ueventToHotplugEvent(m map[string]string) (HotplugEvent, bool) {
	if m["SUBSYSTEM"] != "usb" || m["DEVTYPE"] != "usb_device" {
		return HotplugEvent{}, false
	}
	var ev HotplugEvent
	switch m["ACTION"] {
	case "add":
		ev.Type = DeviceArrived
	case "remove":
		ev.Type = DeviceLeft
	default:
		return HotplugEvent{}, false
	}

	// PRODUCT=idVendor/idProduct/bcdDevice, in hex without 0x or zero padding.
	if parts := strings.Split(m["PRODUCT"], "/"); len(parts) >= 2 {
		if v, err := strconv.ParseUint(parts[0], 16, 16); err == nil {
			ev.VendorID = uint16(v)
		}
		if p, err := strconv.ParseUint(parts[1], 16, 16); err == nil {
			ev.ProductID = uint16(p)
		}
	}
	// TYPE=bDeviceClass/subclass/protocol in decimal.
	if parts := strings.Split(m["TYPE"], "/"); len(parts) >= 1 {
		if c, err := strconv.ParseUint(parts[0], 10, 8); err == nil {
			ev.Class = uint8(c)
		}
	}
	ev.BusNum, _ = strconv.Atoi(m["BUSNUM"])
	ev.DevNum, _ = strconv.Atoi(m["DEVNUM"])
	if name := m["DEVNAME"]; name != "" {
		ev.Path = "/dev/" + name
	}
	return ev, true
}
