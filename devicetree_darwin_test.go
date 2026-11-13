package usb

import (
	"testing"

	"samuelks.com/usb/internal/iokit"
)

func TestBuildDevicesTree(t *testing.T) {
	// One controller (bus 0x20) -> a hub at port 1 -> a webcam at port 1 with two
	// interfaces, mirroring the shape IOKit returns from the IOUSB plane.
	roots := []*iokit.Node{{
		IsController: true,
		ClassName:    "AppleUSBXHCITR",
		Properties:   map[string]any{"locationID": int64(0x20000000)},
		Children: []*iokit.Node{{
			ClassName: "IOUSBHostDevice",
			Properties: map[string]any{
				"locationID":       int64(0x20100000),
				"bDeviceClass":     int64(0x09),
				"idVendor":         int64(0x1e91),
				"idProduct":        int64(0x2004),
				"USB Product Name": "USB2.1 Hub",
				"USB Vendor Name":  "OWC",
				"Device Speed":     int64(2),
				"bcdUSB":           int64(0x0210),
				"USB Address":      int64(2),
			},
			Children: []*iokit.Node{{
				ClassName: "IOUSBHostDevice",
				Properties: map[string]any{
					"locationID":        int64(0x20110000),
					"bDeviceClass":      int64(0x00),
					"idVendor":          int64(0x046d),
					"idProduct":         int64(0x08e5),
					"USB Product Name":  "HD Pro Webcam C920",
					"USB Serial Number": "ABC123",
					"Device Speed":      int64(2),
					"bcdUSB":            int64(0x0200),
					"USB Address":       int64(6),
				},
				Interfaces: []map[string]any{
					{"bInterfaceNumber": int64(0), "bInterfaceClass": int64(0x0e), "bInterfaceSubClass": int64(1), "bInterfaceProtocol": int64(0), "bNumEndpoints": int64(1)},
					{"bInterfaceNumber": int64(1), "bInterfaceClass": int64(0x0e), "bInterfaceSubClass": int64(2), "bInterfaceProtocol": int64(0), "bNumEndpoints": int64(0)},
				},
			}},
		}},
	}}

	devs := buildDevices(roots)
	if len(devs) != 1 {
		t.Fatalf("roots = %d, want 1", len(devs))
	}

	root := devs[0]
	if root.Class != classHub {
		t.Errorf("root.Class = %#x, want hub", byte(root.Class))
	}
	if root.HostControllerDriver != "AppleUSBXHCITR" {
		t.Errorf("root.HostControllerDriver = %q", root.HostControllerDriver)
	}
	if root.BusNum != 0x20 {
		t.Errorf("root.BusNum = %d, want 32", root.BusNum)
	}
	if root.Port != 1 {
		t.Errorf("root.Port = %d, want 1", root.Port)
	}
	if root.NumPorts != 1 {
		t.Errorf("root.NumPorts = %d, want 1", root.NumPorts)
	}

	if len(root.Children) != 1 {
		t.Fatalf("root.Children = %d, want 1", len(root.Children))
	}
	hub := root.Children[0]
	if hub.VendorID != 0x1e91 || hub.ProductID != 0x2004 {
		t.Errorf("hub VID:PID = %04x:%04x", hub.VendorID, hub.ProductID)
	}
	if hub.BusNum != 0x20 {
		t.Errorf("hub.BusNum = %d, want 32 (inherited from controller)", hub.BusNum)
	}
	if hub.Port != 1 {
		t.Errorf("hub.Port = %d, want 1", hub.Port)
	}
	if hub.DevNum != 2 {
		t.Errorf("hub.DevNum = %d, want 2", hub.DevNum)
	}
	if hub.Speed != "480" {
		t.Errorf("hub.Speed = %q, want 480", hub.Speed)
	}
	if hub.USBVersion != "2.10" {
		t.Errorf("hub.USBVersion = %q, want 2.10", hub.USBVersion)
	}
	if hub.Manufacturer != "OWC" || hub.Product != "USB2.1 Hub" {
		t.Errorf("hub names = %q / %q", hub.Manufacturer, hub.Product)
	}

	if len(hub.Children) != 1 {
		t.Fatalf("hub.Children = %d, want 1", len(hub.Children))
	}
	cam := hub.Children[0]
	if cam.Product != "HD Pro Webcam C920" || cam.Serial != "ABC123" {
		t.Errorf("cam product/serial = %q / %q", cam.Product, cam.Serial)
	}
	if cam.Port != 1 {
		t.Errorf("cam.Port = %d, want 1 (nibble of 0x20110000)", cam.Port)
	}
	if cam.NumInterfaces != 2 {
		t.Errorf("cam.NumInterfaces = %d, want 2", cam.NumInterfaces)
	}
	if len(cam.Interfaces) != 2 {
		t.Fatalf("cam.Interfaces = %d, want 2", len(cam.Interfaces))
	}
	if cam.Interfaces[0].Class != 0x0e || cam.Interfaces[0].NumEndpoints != 1 {
		t.Errorf("iface0 = class %#x, %d eps", byte(cam.Interfaces[0].Class), cam.Interfaces[0].NumEndpoints)
	}
	if cam.Interfaces[1].Number != 1 || cam.Interfaces[1].SubClass != 2 {
		t.Errorf("iface1 = number %d, subclass %d", cam.Interfaces[1].Number, cam.Interfaces[1].SubClass)
	}
}

func TestPortFromLocationID(t *testing.T) {
	cases := []struct {
		loc  uint32
		port int
	}{
		{0x20000000, 0}, // controller / root: no port
		{0x20100000, 1}, // tier-1 port 1
		{0x20130000, 3}, // tier-2 port 3
		{0x20154000, 4}, // tier-3 port 4
		{0x00200000, 2},
	}
	for _, c := range cases {
		if got := portFromLocationID(c.loc); got != c.port {
			t.Errorf("portFromLocationID(%#x) = %d, want %d", c.loc, got, c.port)
		}
	}
}

func TestBusFromLocationID(t *testing.T) {
	if got := busFromLocationID(0x20100000); got != 0x20 {
		t.Errorf("busFromLocationID = %d, want 32", got)
	}
	if got := busFromLocationID(0x00100000); got != 0 {
		t.Errorf("busFromLocationID = %d, want 0", got)
	}
}

func TestBCDToVersion(t *testing.T) {
	cases := map[int]string{0: "", 0x0200: "2.00", 0x0210: "2.10", 0x0320: "3.20", 0x0101: "1.01"}
	for bcd, want := range cases {
		if got := bcdToVersion(bcd); got != want {
			t.Errorf("bcdToVersion(%#x) = %q, want %q", bcd, got, want)
		}
	}
}

func TestSpeedString(t *testing.T) {
	cases := []struct {
		speed any
		want  string
	}{
		{int64(0), "1.5"},
		{int64(1), "12"},
		{int64(2), "480"},
		{int64(3), "5000"},
		{int64(4), "10000"},
		{int64(99), ""}, // unknown code
	}
	for _, c := range cases {
		if got := speedString(map[string]any{"Device Speed": c.speed}); got != c.want {
			t.Errorf("speedString(%v) = %q, want %q", c.speed, got, c.want)
		}
	}
	if got := speedString(map[string]any{}); got != "" {
		t.Errorf("speedString(absent) = %q, want empty", got)
	}
}
