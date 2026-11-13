//go:build darwin && usbhw

package usb

import (
	"context"
	"testing"
)

// allDevices flattens the enumerated device tree to a slice.
func allDevices(roots []*Device) []*Device {
	var out []*Device
	var walk func([]*Device)
	walk = func(ds []*Device) {
		for _, d := range ds {
			out = append(out, d)
			walk(d.Children)
		}
	}
	walk(roots)
	return out
}

// TestHandleControlAndStrings opens the first openable device and exercises the
// public handle: a control transfer (device descriptor) and a string-descriptor
// read. Devices owned exclusively by a macOS driver are skipped.
func TestHandleControlAndStrings(t *testing.T) {
	ctx := context.Background()
	roots, err := NewContext().EnumerateDevices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range allDevices(roots) {
		if d.DevPath == "" {
			continue
		}
		h, err := d.Open()
		if err != nil {
			t.Logf("%s (%04x:%04x): open: %v", d.DevPath, d.VendorID, d.ProductID, err)
			continue
		}
		defer h.Close() //nolint:errcheck // test cleanup; a close error is not actionable

		buf := make([]byte, 18)
		n, err := h.ControlTransfer(ctx, 0x80, 0x06, 0x0100, 0, buf)
		if err != nil {
			t.Fatalf("control transfer: %v", err)
		}
		if n != 18 || buf[1] != 0x01 {
			t.Fatalf("device descriptor: n=%d type=%d, want 18/1", n, buf[1])
		}
		vid := uint16(buf[8]) | uint16(buf[9])<<8
		pid := uint16(buf[10]) | uint16(buf[11])<<8
		if vid != d.VendorID || pid != d.ProductID {
			t.Errorf("descriptor VID:PID %04x:%04x != enumerated %04x:%04x", vid, pid, d.VendorID, d.ProductID)
		}

		// iProduct is byte 15 of the device descriptor; read it as a string.
		if iProduct := buf[15]; iProduct != 0 {
			s, err := h.StringDescriptorASCII(ctx, iProduct)
			if err != nil {
				t.Errorf("StringDescriptorASCII(%d): %v", iProduct, err)
			} else {
				t.Logf("opened %04x:%04x product=%q", vid, pid, s)
			}
		}
		return
	}
	t.Skip("no openable device (all owned by drivers / exclusive access)")
}
