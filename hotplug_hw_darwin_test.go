//go:build darwin && usbhw

package usb

import (
	"context"
	"testing"
	"time"
)

// TestHotplugReEnumerate drives a real departure and arrival without anyone
// plugging a device: it re-enumerates an idle device, one this process can
// open exclusively and none of whose interfaces any client holds, and waits
// for HotplugEvents to report it leaving and coming back.
func TestHotplugReEnumerate(t *testing.T) {
	ctx := context.Background()
	roots, err := NewContext().EnumerateDevices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var target *Device
	var h *DeviceHandle
	for _, d := range allDevices(roots) {
		if d.DevPath == "" || len(d.Interfaces) == 0 || len(d.Children) != 0 {
			continue
		}
		idle := true
		for _, in := range d.Interfaces {
			idle = idle && in.Driver == ""
		}
		if !idle {
			continue
		}
		if h, err = d.Open(); err != nil {
			continue
		}
		if h.idev.Opened() {
			target = d
			break
		}
		h.Close() //nolint:errcheck // shared; not usable for a plain re-enumeration
	}
	if target == nil {
		t.Skip("no idle device to re-enumerate")
	}
	defer h.Close() //nolint:errcheck // the device object is gone; nothing to report
	path := target.DevPath
	t.Logf("re-enumerating %04x:%04x at %s", target.VendorID, target.ProductID, path)

	c := NewContext()
	defer c.Close() //nolint:errcheck // test cleanup
	events, err := c.HotplugEvents()
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	err = h.idev.ReEnumerate(0)
	h.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	want := []HotplugEventType{DeviceLeft, DeviceArrived}
	timeout := time.After(10 * time.Second)
	for len(want) > 0 {
		select {
		case ev := <-events:
			if ev.Path != path {
				continue
			}
			t.Logf("%v %04x:%04x bus %d dev %d", ev.Type, ev.VendorID, ev.ProductID, ev.BusNum, ev.DevNum)
			if ev.Type != want[0] || ev.VendorID != target.VendorID || ev.ProductID != target.ProductID {
				t.Fatalf("event %v %04x:%04x, want %v %04x:%04x", ev.Type, ev.VendorID, ev.ProductID, want[0], target.VendorID, target.ProductID)
			}
			want = want[1:]
		case <-timeout:
			t.Fatalf("no %v event within 10s", want[0])
		}
	}
}
