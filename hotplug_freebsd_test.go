package usb

import (
	"maps"
	"testing"
)

func TestDevctlToHotplugEvent(t *testing.T) {
	base := map[string]string{
		"system": "USB", "subsystem": "DEVICE", "type": "ATTACH", "ugen": "ugen1.12",
		"vendor": "0x0627", "product": "0x0001", "devclass": "0x09",
	}
	arrived := HotplugEvent{Type: DeviceArrived, VendorID: 0x0627, ProductID: 1, Class: 9, BusNum: 1, DevNum: 12, Path: "/dev/ugen1.12"}
	left, noIDs := arrived, arrived
	left.Type = DeviceLeft
	noIDs.VendorID, noIDs.ProductID, noIDs.Class = 0, 0, 0
	tests := []struct {
		name   string
		change map[string]string
		want   HotplugEvent
		ok     bool
	}{
		{"attach", nil, arrived, true},
		{"detach", map[string]string{"type": "DETACH"}, left, true},
		{"malformed IDs", map[string]string{"vendor": "x", "product": "", "devclass": "0x100"}, noIDs, true},
		{"interface", map[string]string{"subsystem": "INTERFACE"}, HotplugEvent{}, false},
		{"other system", map[string]string{"system": "DEVFS"}, HotplugEvent{}, false},
		{"other type", map[string]string{"type": "POWER"}, HotplugEvent{}, false},
		{"malformed name", map[string]string{"ugen": "umass0"}, HotplugEvent{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vars := maps.Clone(base)
			maps.Copy(vars, tt.change)
			if got, ok := devctlToHotplugEvent(vars); got != tt.want || ok != tt.ok {
				t.Errorf("got %+v, %v, want %+v, %v", got, ok, tt.want, tt.ok)
			}
		})
	}
}
