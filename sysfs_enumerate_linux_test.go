package usb

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestSysfsEnumerateDevicesTree drives the full sysfsEnumerateDevices path against
// a captured sysfs tree laid down on disk, with the symlinks real sysfs uses: the
// entries under bus/usb/devices point into devices/, and the driver attributes are
// symlinks too. os.OpenRoot follows symlinks within the root, so this covers root
// selection, recursion, descriptor decoding, attribute reads, and endpoint and
// driver resolution.
func TestSysfsEnumerateDevicesTree(t *testing.T) {
	base := t.TempDir()

	mkdir := func(parts ...string) string {
		p := filepath.Join(append([]string{base}, parts...)...)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write := func(dir, name, val string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(val), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// writeAttrs writes text attributes the way the kernel formats them, with a
	// trailing newline.
	writeAttrs := func(dir string, attrs map[string]string) {
		for k, v := range attrs {
			write(dir, k, v+"\n")
		}
	}
	symlink := func(target, linkDir, linkName string) {
		if err := os.Symlink(target, filepath.Join(linkDir, linkName)); err != nil {
			t.Fatal(err)
		}
	}
	// An 18-byte device descriptor that decodes cleanly. The parsed Device fields
	// come from the attribute files, not this blob.
	devDesc := func(vid, pid byte) string {
		return string([]byte{
			18, 0x01, 0x00, 0x02, 0x09, 0x00, 0x00, 0x40,
			vid, 0x00, pid, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		})
	}
	// A full HID keyboard blob: device, config, interface, and an interrupt IN
	// endpoint with bInterval=10, so the blob ends in 0x0a, the byte a newline
	// trim would drop.
	hidDesc := devDesc(0x6d, 0x2b) + string([]byte{
		9, 0x02, 25, 0x00, 0x01, 0x01, 0x00, 0xa0, 0x31,
		9, 0x04, 0x00, 0x00, 0x01, 0x03, 0x01, 0x01, 0x00,
		7, 0x05, 0x81, 0x03, 0x08, 0x00, 0x0a,
	})

	// Root hub usb1 lives under a host-controller directory, whose "driver"
	// symlink names the controller driver.
	xhci := mkdir("devices", "xhci")
	symlink("xhci_hcd", xhci, "driver")
	usb1 := mkdir("devices", "xhci", "usb1")
	write(usb1, "descriptors", devDesc(0x6b, 0x02))
	writeAttrs(usb1, map[string]string{
		"bDeviceClass": "09", "bDeviceSubClass": "00", "bDeviceProtocol": "00",
		"idVendor": "1d6b", "idProduct": "0002", "version": " 2.00", "speed": "480",
		"bMaxPower": "0mA", "maxchild": "4", "bNumInterfaces": " 1", "bmAttributes": "e0",
		"busnum": "1", "devnum": "1",
	})

	// Child device 1-1, an HID keyboard, under the root hub.
	dev := mkdir("devices", "xhci", "usb1", "1-1")
	write(dev, "descriptors", hidDesc)
	writeAttrs(dev, map[string]string{
		"bDeviceClass": "00", "bDeviceSubClass": "00", "bDeviceProtocol": "00",
		"idVendor": "046d", "idProduct": "c52b", "version": " 2.00", "speed": "12",
		"bMaxPower": "98mA", "maxchild": "0", "bNumInterfaces": " 1", "bmAttributes": "a0",
		"busnum": "1", "devnum": "4", "manufacturer": "Logitech", "product": "USB Receiver",
	})

	// Interface 0 of the child, with a bound driver and one interrupt endpoint.
	iface := mkdir("devices", "xhci", "usb1", "1-1", "1-1:1.0")
	writeAttrs(iface, map[string]string{
		"bInterfaceNumber": "00", "bAlternateSetting": " 0", "bInterfaceClass": "03",
		"bInterfaceSubClass": "01", "bInterfaceProtocol": "01", "bNumEndpoints": "01",
	})
	symlink("usbhid", iface, "driver")
	ep := mkdir("devices", "xhci", "usb1", "1-1", "1-1:1.0", "ep_81")
	writeAttrs(ep, map[string]string{
		"bEndpointAddress": "81", "bmAttributes": "03", "wMaxPacketSize": "0008",
		"bInterval": "0a", "type": "Interrupt",
	})

	// Device 1-2 was unplugged mid-walk: its directory is left with no
	// attributes. It must be skipped without failing the enumeration.
	mkdir("devices", "xhci", "usb1", "1-2")

	// The bus view, whose entries are symlinks into devices/. Only the "usb*"
	// entry is treated as a root.
	busDevices := mkdir("bus", "usb", "devices")
	symlink("../../../devices/xhci/usb1", busDevices, "usb1")
	symlink("../../../devices/xhci/usb1/1-1", busDevices, "1-1")

	roots, err := sysfsEnumerateDevices(context.Background(), base)
	if err != nil {
		t.Fatal(err)
	}
	if len(roots) != 1 {
		t.Fatalf("roots = %d, want 1", len(roots))
	}
	root := roots[0]
	if root.VendorID != 0x1d6b || root.ProductID != 0x0002 || root.Class != 0x09 {
		t.Errorf("root = %04x:%04x class %#x, want 1d6b:0002 class 0x09", root.VendorID, root.ProductID, root.Class)
	}
	if root.HostControllerDriver != "xhci_hcd" {
		t.Errorf("root HostControllerDriver = %q, want xhci_hcd", root.HostControllerDriver)
	}
	if root.NumPorts != 4 || root.Speed != "480" {
		t.Errorf("root NumPorts=%d Speed=%q, want 4/480", root.NumPorts, root.Speed)
	}

	if len(root.Children) != 1 {
		t.Fatalf("root children = %d, want 1", len(root.Children))
	}
	child := root.Children[0]
	if child.VendorID != 0x046d || child.ProductID != 0xc52b {
		t.Errorf("child = %04x:%04x, want 046d:c52b", child.VendorID, child.ProductID)
	}
	if child.NumInterfaces != 1 {
		t.Errorf("child NumInterfaces = %d, want 1", child.NumInterfaces)
	}
	if child.Manufacturer != "Logitech" || child.Product != "USB Receiver" {
		t.Errorf("child strings = %q/%q, want Logitech/USB Receiver", child.Manufacturer, child.Product)
	}
	if child.Descriptor == nil || len(child.Descriptor.Configurations) != 1 {
		t.Fatalf("child descriptor = %+v, want one configuration", child.Descriptor)
	}
	cfg := child.Descriptor.Configurations[0]
	if len(cfg.Interfaces) != 1 || len(cfg.Interfaces[0].AltSettings) != 1 ||
		len(cfg.Interfaces[0].AltSettings[0].Endpoints) != 1 {
		t.Fatalf("child config = %+v, want one interface with one endpoint", cfg)
	}
	if e := cfg.Interfaces[0].AltSettings[0].Endpoints[0]; e.EndpointAddress != 0x81 || e.Interval != 10 {
		t.Errorf("descriptor endpoint = %+v, want addr 0x81 interval 10", e)
	}
	if child.MaxPowerMilliAmps != 98 || child.DevPath != "/dev/bus/usb/001/004" || child.Port != 1 {
		t.Errorf("child power=%d devpath=%q port=%d, want 98 /dev/bus/usb/001/004 1",
			child.MaxPowerMilliAmps, child.DevPath, child.Port)
	}

	if len(child.Interfaces) != 1 {
		t.Fatalf("child interfaces = %d, want 1", len(child.Interfaces))
	}
	in := child.Interfaces[0]
	if in.Number != 0 || in.Class != 0x03 || in.Driver != "usbhid" {
		t.Errorf("interface = num %d class %#x driver %q, want 0/0x03/usbhid", in.Number, in.Class, in.Driver)
	}
	if len(in.Endpoints) != 1 {
		t.Fatalf("interface endpoints = %d, want 1", len(in.Endpoints))
	}
	if e := in.Endpoints[0]; e.Address != 0x81 || e.MaxPacketSize != 8 || e.Type != "Interrupt" {
		t.Errorf("endpoint = %+v, want addr 0x81 maxpkt 8 type Interrupt", e)
	}
}
