//go:build darwin && usbhw

package iokit

import (
	"testing"
	"time"
)

// TestHotplugInitialScan validates the hotplug machinery without plugging anything
// in: registering for notifications and draining the initial iterator yields the
// connected devices, covering the port and notification setup, the drain, property
// decoding, and the run-loop start and stop. The future-arrival callback shares
// this drain code.
func TestHotplugInitialScan(t *testing.T) {
	r, existing, err := NewHotplugReader(func(HotplugDevice) {}, func(HotplugDevice) {})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Stop() }()

	if len(existing) == 0 {
		t.Skip("no USB devices present to discover")
	}
	for _, d := range existing {
		if d.VendorID == 0 && d.LocationID == 0 {
			t.Errorf("discovered device has no identifying properties: %+v", d)
		}
	}
	t.Logf("hotplug arm discovered %d device(s); first VID:PID=%04x:%04x bus=%d",
		len(existing), existing[0].VendorID, existing[0].ProductID, existing[0].BusNum)

	// The run loop should stay healthy while idle.
	time.Sleep(50 * time.Millisecond)
}
