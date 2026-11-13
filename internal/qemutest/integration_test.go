//go:build usbhw && linux

// These tests drive the real kernel USB stack against emulated devices under the
// qemu-test tool, a go test -exec wrapper that boots a Linux VM with
// QEMU-emulated USB controllers and devices and runs the test binary as root:
//
//	qemu-test test -module xhci_pci -module usbhid \
//	    -qemu.device qemu-xhci,id=xhci -qemu.device usb-kbd,bus=xhci.0 \
//	    -- -tags usbhw -v ./internal/qemutest
//
// Each test discovers the device it needs by enumeration and skips when none is
// present, so a given device set runs only the relevant subset. Devices are found
// purely by walking the enumerated tree, never from environment variables.
package qemutest

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/binary"
	"os"
	"strings"
	"testing"
	"time"

	"samuelks.com/usb"
)

// USB class codes (bInterfaceClass).
const (
	classAudio       = 0x01
	classHID         = 0x03
	classMassStorage = 0x08
)

// USB endpoint transfer types (low two bits of bmAttributes).
const (
	xferControl   = 0x00
	xferIso       = 0x01
	xferBulk      = 0x02
	xferInterrupt = 0x03
)

// enumerate returns every device in the bus tree, flattened. It skips the test if
// enumeration is unavailable.
func enumerate(t *testing.T) []*usb.Device {
	t.Helper()
	c := usb.NewContext()
	t.Cleanup(func() { _ = c.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	devs, err := c.EnumerateDevices(ctx)
	if err != nil {
		t.Skipf("enumerate USB devices: %v", err)
	}
	return flatten(devs)
}

// flatten walks a device tree depth-first into a single slice.
func flatten(devs []*usb.Device) []*usb.Device {
	var out []*usb.Device
	for _, d := range devs {
		out = append(out, d)
		out = append(out, flatten(d.Children)...)
	}
	return out
}

// requireDevice returns the first enumerated device satisfying pred, or skips the
// test naming what was needed.
func requireDevice(t *testing.T, why string, pred func(*usb.Device) bool) *usb.Device {
	t.Helper()
	for _, d := range enumerate(t) {
		if pred(d) {
			return d
		}
	}
	t.Skipf("no %s present; attach a matching QEMU device via -qemu.device", why)
	return nil
}

// openable matches any device with a device node and a parsed descriptor.
func openable(d *usb.Device) bool {
	return d.DevPath != "" && d.Descriptor != nil && d.Descriptor.Device != nil
}

// hasInterfaceClass reports whether any alternate setting of the device declares
// the given bInterfaceClass. Interface class is the robust way to identify a
// device, since bDeviceClass is usually 0x00, deferring to the interfaces.
func hasInterfaceClass(d *usb.Device, class byte) bool {
	if d == nil || d.Descriptor == nil {
		return false
	}
	for _, cfg := range d.Descriptor.Configurations {
		for _, ci := range cfg.Interfaces {
			for _, alt := range ci.AltSettings {
				if alt.InterfaceClass == class {
					return true
				}
			}
		}
	}
	return false
}

// findEndpoint returns the first endpoint of the given transfer type and
// direction within an alternate setting.
func findEndpoint(alt *usb.InterfaceDescriptor, xferType byte, dir usb.Direction) (*usb.EndpointDescriptor, bool) {
	for _, ep := range alt.Endpoints {
		if ep.Attributes&0x03 == xferType && ep.EndpointAddress&0x80 == byte(dir) {
			return ep, true
		}
	}
	return nil, false
}

// interfaceWithEndpoint finds an alternate setting of the given class exposing an
// endpoint of the given transfer type and direction, returning the interface
// number to claim, the alternate setting, and the endpoint, so callers never
// hardcode either number.
func interfaceWithEndpoint(d *usb.Device, class, xferType byte, dir usb.Direction) (ifaceNum int, alt *usb.InterfaceDescriptor, ep *usb.EndpointDescriptor, ok bool) {
	if d == nil || d.Descriptor == nil {
		return 0, nil, nil, false
	}
	for _, cfg := range d.Descriptor.Configurations {
		for _, ci := range cfg.Interfaces {
			for _, a := range ci.AltSettings {
				if a.InterfaceClass != class {
					continue
				}
				if e, found := findEndpoint(a, xferType, dir); found {
					return int(a.InterfaceNumber), a, e, true
				}
			}
		}
	}
	return 0, nil, nil, false
}

// logKernelUSBConfig dumps the kernel's USB config, where /proc/config.gz exposes
// it, so a missing class driver is easy to diagnose.
func logKernelUSBConfig(t *testing.T) {
	t.Helper()
	f, err := os.Open("/proc/config.gz")
	if err != nil {
		t.Logf("kernel config unavailable: %v", err)
		return
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Logf("kernel config gunzip: %v", err)
		return
	}
	defer func() { _ = gz.Close() }()
	sc := bufio.NewScanner(gz)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "CONFIG_USB") || strings.Contains(line, "XHCI") || strings.Contains(line, "SND_USB") || strings.Contains(line, "UAS") {
			t.Logf("kernel: %s", line)
		}
	}
}

// TestEnumerateTopology checks that the bus enumerates into a tree with at least
// one root hub and parsed descriptors, logging the topology and kernel USB config
// as a capability probe.
func TestEnumerateTopology(t *testing.T) {
	devs := enumerate(t)
	if len(devs) == 0 {
		t.Skip("no USB devices enumerated (is a controller like qemu-xhci attached?)")
	}
	var rootHubs int
	for _, d := range devs {
		t.Logf("bus=%d dev=%d port=%d %04x:%04x class=%#02x speed=%q hcd=%q product=%q path=%s",
			d.BusNum, d.DevNum, d.Port, d.VendorID, d.ProductID, byte(d.Class), d.Speed, d.HostControllerDriver, d.Product, d.DevPath)
		if d.HostControllerDriver != "" {
			rootHubs++
		}
		if d.Descriptor == nil || d.Descriptor.Device == nil {
			t.Errorf("device bus=%d dev=%d has no parsed descriptor", d.BusNum, d.DevNum)
		}
	}
	if rootHubs == 0 {
		t.Error("expected at least one root hub (HostControllerDriver set); is qemu-xhci attached?")
	}
	logKernelUSBConfig(t)
}

// TestOpenAndQuery opens a real device through the ioctl layer and reads its
// capabilities, speed, and active configuration.
func TestOpenAndQuery(t *testing.T) {
	dev := requireDevice(t, "openable device", openable)
	h, err := dev.Open()
	if err != nil {
		t.Fatalf("Open(%s): %v", dev.DevPath, err)
	}
	t.Cleanup(func() { _ = h.Close() })

	ctx := context.Background()
	if _, err := h.Capabilities(ctx); err != nil {
		t.Errorf("Capabilities: %v", err)
	}
	if _, err := h.Speed(ctx); err != nil {
		t.Errorf("Speed: %v", err)
	}
	cfgVal, err := h.ActiveConfiguration(ctx)
	if err != nil {
		t.Fatalf("ActiveConfiguration: %v", err)
	}
	cfg, err := h.ActiveConfigDescriptor(ctx)
	if err != nil {
		t.Fatalf("ActiveConfigDescriptor: %v", err)
	}
	if int(cfg.ConfigurationValue) != cfgVal {
		t.Errorf("active config value = %d, descriptor reports %d", cfgVal, cfg.ConfigurationValue)
	}
}

// TestControlGetDescriptor performs a real synchronous GET_DESCRIPTOR control
// transfer and compares the returned IDs with the enumerated ones.
func TestControlGetDescriptor(t *testing.T) {
	dev := requireDevice(t, "openable device", openable)
	h, err := dev.Open()
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	buf := make([]byte, 18)
	// Device-to-host standard device request, GET_DESCRIPTOR, device descriptor
	// index 0.
	n, err := h.ControlTransfer(ctx, 0x80, 0x06, 0x0100, 0, buf)
	if err != nil {
		t.Fatalf("ControlTransfer GET_DESCRIPTOR(DEVICE): %v", err)
	}
	if n < 18 {
		t.Fatalf("device descriptor short read: %d bytes", n)
	}
	gotVID := binary.LittleEndian.Uint16(buf[8:])
	gotPID := binary.LittleEndian.Uint16(buf[10:])
	if gotVID != dev.VendorID || gotPID != dev.ProductID {
		t.Errorf("control VID:PID = %04x:%04x, enumerated %04x:%04x", gotVID, gotPID, dev.VendorID, dev.ProductID)
	}
}

// TestStringDescriptors reads the product string over a real control transfer and
// checks it against the enumerated value.
func TestStringDescriptors(t *testing.T) {
	dev := requireDevice(t, "device with a product string", func(d *usb.Device) bool {
		return openable(d) && d.Descriptor.Device.ProductIndex != 0
	})
	h, err := dev.Open()
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	product, err := h.ProductString(ctx)
	if err != nil {
		t.Fatalf("ProductString: %v", err)
	}
	if product == "" {
		t.Error("ProductString empty despite a non-zero product string index")
	}
	if dev.Product != "" && product != dev.Product {
		t.Errorf("ProductString = %q, sysfs Product = %q", product, dev.Product)
	}
	t.Logf("product=%q", product)
}
