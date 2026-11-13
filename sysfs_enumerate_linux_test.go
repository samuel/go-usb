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

	// Root hub usb1 lives under a host-controller directory, whose "driver"
	// symlink names the controller driver.
	xhci := mkdir("devices", "xhci")
	symlink("xhci_hcd", xhci, "driver")
	usb1 := mkdir("devices", "xhci", "usb1")
	write(usb1, "descriptors", devDesc(0x6b, 0x02))
	for k, v := range map[string]string{
		"bDeviceClass": "09", "bDeviceSubClass": "00", "bDeviceProtocol": "00",
		"idVendor": "1d6b", "idProduct": "0002", "version": " 2.00", "speed": "480",
		"bMaxPower": "0mA", "maxchild": "4", "bNumInterfaces": "1", "busnum": "1", "devnum": "1",
	} {
		write(usb1, k, v)
	}

	// Child device 1-1, an HID keyboard, under the root hub.
	dev := mkdir("devices", "xhci", "usb1", "1-1")
	write(dev, "descriptors", devDesc(0x6d, 0x2b))
	for k, v := range map[string]string{
		"bDeviceClass": "00", "bDeviceSubClass": "00", "bDeviceProtocol": "00",
		"idVendor": "046d", "idProduct": "c52b", "version": " 2.00", "speed": "12",
		"bMaxPower": "98mA", "maxchild": "0", "bNumInterfaces": "1", "busnum": "1", "devnum": "4",
	} {
		write(dev, k, v)
	}

	// Interface 0 of the child, with a bound driver and one interrupt endpoint.
	iface := mkdir("devices", "xhci", "usb1", "1-1", "1-1:1.0")
	for k, v := range map[string]string{
		"bInterfaceNumber": "00", "bInterfaceClass": "03", "bInterfaceSubClass": "01",
		"bInterfaceProtocol": "01", "bNumEndpoints": "1",
	} {
		write(iface, k, v)
	}
	symlink("usbhid", iface, "driver")
	ep := mkdir("devices", "xhci", "usb1", "1-1", "1-1:1.0", "ep_81")
	for k, v := range map[string]string{
		"bEndpointAddress": "81", "bmAttributes": "03", "wMaxPacketSize": "0008",
		"bInterval": "0a", "type": "Interrupt",
	} {
		write(ep, k, v)
	}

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
