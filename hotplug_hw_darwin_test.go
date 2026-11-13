//go:build darwin && usbhw

package usb

import (
	"testing"
	"time"
)

// TestHotplugContextManual exercises the full public hotplug path on macOS
// (Context.HotplugEvents → IOKit notifications → CFRunLoop callback → channel). It
// requires a human to plug or unplug a USB device within the window; with no event
// it skips. The notification/iterator/property machinery itself is validated
// deterministically by the iokit package's TestHotplugInitialScan.
func TestHotplugContextManual(t *testing.T) {
	c := NewContext()
	defer func() { _ = c.Close() }()

	ch, err := c.HotplugEvents()
	if err != nil {
		t.Fatal(err)
	}
	t.Log("plug or unplug a USB device within 2s to exercise hotplug...")
	select {
	case ev := <-ch:
		t.Logf("hotplug event: %v %04x:%04x bus=%d", ev.Type, ev.VendorID, ev.ProductID, ev.BusNum)
	case <-time.After(2 * time.Second):
		t.Skip("no hotplug event observed (plug/unplug a device to exercise this path)")
	}
}
