//go:build darwin && usbhw

package usb

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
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
				// The enumerated descriptor gives ProductString its index.
				if ps, err := h.ProductString(ctx); err != nil || ps != s {
					t.Errorf("ProductString = %q, %v; want %q", ps, err, s)
				}
			}
		}
		return
	}
	t.Skip("no openable device (all owned by drivers / exclusive access)")
}

// speedNames maps Device.Speed, the enumerated Mbit/s string, to the handle's
// Speed.
var speedNames = map[string]Speed{
	"1.5": SpeedLow, "12": SpeedFull, "480": SpeedHigh, "5000": SpeedSuper, "10000": SpeedSuperPlus, "20000": SpeedSuperPlus,
}

// TestHandleQueries opens every device and checks that Speed agrees with
// enumeration, that ConnectInfo and Capabilities work, and that KernelDriver
// reports each interface's owner. Devices another client holds open, such as
// hubs, open shared, so every device is covered.
func TestHandleQueries(t *testing.T) {
	ctx := context.Background()
	roots, err := NewContext().EnumerateDevices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var opened, shared int
	for _, d := range allDevices(roots) {
		if d.DevPath == "" {
			continue // a synthesized root hub
		}
		h, err := d.Open()
		if err != nil {
			t.Errorf("%04x:%04x: open: %v", d.VendorID, d.ProductID, err)
			continue
		}
		opened++
		if !h.idev.Opened() {
			shared++
		}
		speed, err := h.Speed(ctx)
		if err != nil {
			t.Errorf("%04x:%04x: Speed: %v", d.VendorID, d.ProductID, err)
		} else if want, ok := speedNames[d.Speed]; ok && speed != want {
			t.Errorf("%04x:%04x: Speed = %d, enumeration says %s Mbit/s", d.VendorID, d.ProductID, speed, d.Speed)
		}
		info, err := h.ConnectInfo(ctx)
		if err != nil || int(info.DevNum) != d.DevNum {
			t.Errorf("%04x:%04x: ConnectInfo = %+v, %v; enumeration says address %d", d.VendorID, d.ProductID, info, err, d.DevNum)
		}
		if info.LowSpeed != (speed == SpeedLow) {
			t.Errorf("%04x:%04x: LowSpeed = %v with speed %d", d.VendorID, d.ProductID, info.LowSpeed, speed)
		}
		if caps, err := h.Capabilities(ctx); err != nil || caps != CapNoPacketSizeLim {
			t.Errorf("%04x:%04x: Capabilities = %#x, %v", d.VendorID, d.ProductID, caps, err)
		}
		for _, in := range d.Interfaces {
			drv, err := h.KernelDriver(ctx, in.Number)
			if err != nil {
				t.Errorf("%04x:%04x: KernelDriver(%d): %v", d.VendorID, d.ProductID, in.Number, err)
			}
			t.Logf("%04x:%04x shared=%v speed=%d addr=%d iface %d owner %q",
				d.VendorID, d.ProductID, !h.idev.Opened(), speed, info.DevNum, in.Number, drv)
			if drv != "" || h.ClaimInterface(ctx, in.Number) != nil {
				continue
			}
			// A claim makes this process the owner.
			drv, err = h.KernelDriver(ctx, in.Number)
			if want := fmt.Sprintf("pid %d,", os.Getpid()); err != nil || !strings.HasPrefix(drv, want) {
				t.Errorf("%04x:%04x: KernelDriver(%d) after claim = %q, %v; want prefix %q", d.VendorID, d.ProductID, in.Number, drv, err, want)
			}
		}
		if _, err := h.KernelDriver(ctx, 200); err == nil {
			t.Errorf("%04x:%04x: KernelDriver(200) succeeded", d.VendorID, d.ProductID)
		}
		if err := h.DropPrivileges(ctx, 1); !errors.Is(err, ErrUnsupported) {
			t.Errorf("DropPrivileges = %v, want ErrUnsupported", err)
		}
		if err := h.Close(); err != nil {
			t.Errorf("%04x:%04x: Close: %v", d.VendorID, d.ProductID, err)
		}
	}
	if opened == 0 {
		t.Skip("no devices")
	}
	t.Logf("opened %d devices, %d shared", opened, shared)
}

// TestSharedHandleControl opens a device another client holds open (a hub) and
// reads its device descriptor, which a shared handle still serves, while
// SetConfiguration and Reset fail with ErrAccess.
func TestSharedHandleControl(t *testing.T) {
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
			continue
		}
		if h.idev.Opened() {
			h.Close() //nolint:errcheck // not the device this test wants
			continue
		}
		defer h.Close() //nolint:errcheck // test cleanup; a close error is not actionable
		buf := make([]byte, 18)
		if n, err := h.ControlTransfer(ctx, 0x80, 0x06, 0x0100, 0, buf); err != nil || n != 18 || buf[1] != 0x01 {
			t.Fatalf("device descriptor on a shared handle: n=%d err=%v", n, err)
		}
		if cfg, err := h.ActiveConfiguration(ctx); err != nil || cfg == 0 {
			t.Errorf("ActiveConfiguration = %d, %v", cfg, err)
		}
		if err := h.SetConfiguration(ctx, 1); !errors.Is(err, ErrAccess) {
			t.Errorf("SetConfiguration = %v, want ErrAccess", err)
		}
		if err := h.Reset(ctx); !errors.Is(err, ErrAccess) {
			t.Errorf("Reset = %v, want ErrAccess", err)
		}
		t.Logf("shared handle on %04x:%04x works", d.VendorID, d.ProductID)
		return
	}
	t.Skip("no device is held open by another client")
}

// TestEnumeratedDescriptors checks the descriptor tree enumeration builds from
// the registry against the descriptors read from each device over control
// transfers.
func TestEnumeratedDescriptors(t *testing.T) {
	ctx := context.Background()
	roots, err := NewContext().EnumerateDevices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, d := range allDevices(roots) {
		if d.DevPath == "" {
			continue
		}
		if d.Descriptor == nil {
			t.Errorf("%04x:%04x: no descriptor", d.VendorID, d.ProductID)
			continue
		}
		h, err := d.Open()
		if err != nil {
			t.Errorf("%04x:%04x: open: %v", d.VendorID, d.ProductID, err)
			continue
		}
		blob := make([]byte, 18)
		if _, err := h.ControlTransfer(ctx, 0x80, 0x06, 0x0100, 0, blob); err != nil {
			t.Errorf("%04x:%04x: device descriptor: %v", d.VendorID, d.ProductID, err)
			h.Close() //nolint:errcheck // test cleanup
			continue
		}
		for i := range int(blob[17]) {
			hdr := make([]byte, 9)
			if _, err := h.ControlTransfer(ctx, 0x80, 0x06, 0x0200|uint16(i), 0, hdr); err != nil {
				t.Errorf("%04x:%04x: config %d header: %v", d.VendorID, d.ProductID, i, err)
				break
			}
			cfg := make([]byte, binary.LittleEndian.Uint16(hdr[2:]))
			if _, err := h.ControlTransfer(ctx, 0x80, 0x06, 0x0200|uint16(i), 0, cfg); err != nil {
				t.Errorf("%04x:%04x: config %d: %v", d.VendorID, d.ProductID, i, err)
				break
			}
			blob = append(blob, cfg...)
		}
		h.Close() //nolint:errcheck // test cleanup
		want, err := DecodeDescriptor(bytes.NewReader(blob))
		if err != nil {
			t.Errorf("%04x:%04x: decode: %v", d.VendorID, d.ProductID, err)
			continue
		}
		if !reflect.DeepEqual(d.Descriptor, want) {
			t.Errorf("%04x:%04x: enumerated descriptor differs from the device's:\n got %+v\nwant %+v", d.VendorID, d.ProductID, d.Descriptor, want)
		}
		checked++
	}
	if checked == 0 {
		t.Skip("no devices")
	}
	t.Logf("checked %d devices", checked)
}

// TestHubPortInfo checks every hub's port map against enumeration: the port
// count, each child's address on its port, and empty ports elsewhere. Hubs
// open shared, so no privilege is needed.
func TestHubPortInfo(t *testing.T) {
	ctx := context.Background()
	roots, err := NewContext().EnumerateDevices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hubs := 0
	for _, d := range allDevices(roots) {
		if d.DevPath == "" {
			continue
		}
		h, err := d.Open()
		if err != nil {
			t.Errorf("%04x:%04x: open: %v", d.VendorID, d.ProductID, err)
			continue
		}
		info, err := h.HubPortInfo(ctx)
		h.Close() //nolint:errcheck // test cleanup
		if d.Class != classHub {
			if err == nil {
				t.Errorf("%04x:%04x: HubPortInfo succeeded on a non-hub", d.VendorID, d.ProductID)
			}
			continue
		}
		if err != nil {
			t.Errorf("%04x:%04x: HubPortInfo: %v", d.VendorID, d.ProductID, err)
			continue
		}
		hubs++
		want := make([]byte, d.NumPorts)
		for _, c := range d.Children {
			if c.Port < 1 || c.Port > len(want) {
				t.Errorf("%04x:%04x: child on port %d of %d", d.VendorID, d.ProductID, c.Port, len(want))
				continue
			}
			want[c.Port-1] = byte(c.DevNum)
		}
		if info.NumPorts != d.NumPorts || !slices.Equal(info.Ports, want) {
			t.Errorf("%04x:%04x: HubPortInfo = %d %v, enumeration says %d %v", d.VendorID, d.ProductID, info.NumPorts, info.Ports, d.NumPorts, want)
		}
		t.Logf("%04x:%04x: %d ports %v", d.VendorID, d.ProductID, info.NumPorts, info.Ports)
	}
	if hubs == 0 {
		t.Skip("no hub")
	}
}
