package usb

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"samuelks.com/usb/internal/ugen"
)

// newHotplugReader connects to devd, or reads /dev/devctl directly when devd is
// not running, and delivers each USB device attach or detach as a HotplugEvent.
// If neither can be opened it returns ErrHotplugUnsupported.
var newHotplugReader = func(onEvent func(HotplugEvent)) (hotplugReader, error) {
	r, err := ugen.NewHotplugReader(func(vars map[string]string) {
		if ev, ok := devctlToHotplugEvent(vars); ok {
			onEvent(ev)
		}
	}, func() { onEvent(HotplugEvent{Type: HotplugEventsLost}) })
	if err != nil {
		return nil, errors.Join(ErrHotplugUnsupported, err)
	}
	return r, nil
}

// devctlToHotplugEvent maps a kernel USB notification to a HotplugEvent,
// reporting false for anything that is not a device attach or detach. The kernel
// also sends one per interface.
func devctlToHotplugEvent(vars map[string]string) (HotplugEvent, bool) {
	if vars["system"] != "USB" || vars["subsystem"] != "DEVICE" {
		return HotplugEvent{}, false
	}
	var ev HotplugEvent
	switch vars["type"] {
	case "ATTACH":
		ev.Type = DeviceArrived
	case "DETACH":
		ev.Type = DeviceLeft
	default:
		return HotplugEvent{}, false
	}
	name := vars["ugen"] // ugenB.D
	if _, err := fmt.Sscanf(name, "ugen%d.%d", &ev.BusNum, &ev.DevNum); err != nil {
		return HotplugEvent{}, false
	}
	ev.Path = "/dev/" + name
	ev.VendorID = uint16(hexVar(vars["vendor"], 16))
	ev.ProductID = uint16(hexVar(vars["product"], 16))
	ev.Class = uint8(hexVar(vars["devclass"], 8))
	return ev, true
}

// hexVar parses a value such as "0x0627", returning 0 if it is malformed.
func hexVar(s string, bits int) uint64 {
	v, err := strconv.ParseUint(strings.TrimPrefix(s, "0x"), 16, bits)
	if err != nil {
		return 0
	}
	return v
}
