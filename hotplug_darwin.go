package usb

import (
	"fmt"

	"samuelks.com/usb/internal/iokit"
)

// newHotplugReader starts the IOKit hotplug source and delivers each device
// arrival or removal as a HotplugEvent. Devices already present when monitoring
// starts are not reported as arrivals.
var newHotplugReader = func(onEvent func(HotplugEvent)) (hotplugReader, error) {
	r, _, err := iokit.NewHotplugReader(
		func(d iokit.HotplugDevice) { onEvent(hotplugEventFrom(DeviceArrived, d)) },
		func(d iokit.HotplugDevice) { onEvent(hotplugEventFrom(DeviceLeft, d)) },
	)
	if err != nil {
		return nil, err
	}
	return r, nil
}

func hotplugEventFrom(typ HotplugEventType, d iokit.HotplugDevice) HotplugEvent {
	return HotplugEvent{
		Type:      typ,
		VendorID:  d.VendorID,
		ProductID: d.ProductID,
		Class:     d.Class,
		BusNum:    d.BusNum,
		DevNum:    d.DevNum,
		Path:      fmt.Sprintf("iokit://%d", d.LocationID),
	}
}
