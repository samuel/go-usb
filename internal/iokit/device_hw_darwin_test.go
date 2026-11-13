//go:build darwin && usbhw

package iokit

import "testing"

// locationIDs flattens the device subtree (excluding controllers) to their
// Apple locationIDs.
func locationIDs(nodes []*Node) []uint32 {
	var out []uint32
	var walk func(ns []*Node)
	walk = func(ns []*Node) {
		for _, n := range ns {
			if !n.IsController {
				if v, ok := n.Properties["locationID"].(int64); ok {
					out = append(out, uint32(v))
				}
			}
			walk(n.Children)
		}
	}
	walk(nodes)
	return out
}

// TestDeviceControlTransfer opens the first device that will open and reads its
// device descriptor over a control transfer, exercising the full IOUSBLib COM
// path. Devices owned exclusively by a driver are skipped.
func TestDeviceControlTransfer(t *testing.T) {
	roots, err := Enumerate()
	if err != nil {
		t.Fatal(err)
	}
	locs := locationIDs(roots)
	if len(locs) == 0 {
		t.Skip("no USB devices present")
	}

	for _, loc := range locs {
		d, err := OpenDevice(loc)
		if err != nil {
			t.Logf("locationID %#x: open failed: %v", loc, err)
			continue
		}
		defer d.Close() //nolint:errcheck // test cleanup; a close error is not actionable

		buf := make([]byte, 18)
		n, err := d.Control(0x80, 0x06, 0x0100, 0, buf) // GET_DESCRIPTOR(device)
		if err != nil {
			t.Errorf("locationID %#x: control transfer: %v", loc, err)
			return
		}
		if n != 18 || buf[1] != 0x01 {
			t.Errorf("device descriptor: n=%d bDescriptorType=%d, want 18/1", n, buf[1])
		}
		vid := uint16(buf[8]) | uint16(buf[9])<<8
		pid := uint16(buf[10]) | uint16(buf[11])<<8
		cfg, err := d.GetConfiguration()
		if err != nil {
			t.Errorf("GetConfiguration: %v", err)
		}
		t.Logf("opened %#x: VID:PID=%04x:%04x activeConfig=%d", loc, vid, pid, cfg)
		return
	}
	t.Skip("no openable device (all owned by drivers / exclusive access)")
}
