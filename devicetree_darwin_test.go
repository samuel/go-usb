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
		NumPorts:     2,
		Children: []*iokit.Node{{
			NumPorts:  4,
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
					"locationID":               int64(0x20110000),
					"bDeviceClass":             int64(0x00),
					"idVendor":                 int64(0x046d),
					"idProduct":                int64(0x08e5),
					"USB Product Name":         "HD Pro Webcam C920",
					"USB Serial Number":        "ABC123",
					"Device Speed":             int64(2),
					"bcdUSB":                   int64(0x0200),
					"USB Address":              int64(6),
					"bMaxPacketSize0":          int64(64),
					"bcdDevice":                int64(0x0011),
					"iManufacturer":            int64(0),
					"iProduct":                 int64(2),
					"iSerialNumber":            int64(1),
					"bNumConfigurations":       int64(1),
					"kUSBCurrentConfiguration": int64(1),
				},
				Interfaces: []iokit.InterfaceNode{
					{Properties: map[string]any{"bInterfaceNumber": int64(0), "bInterfaceClass": int64(0x0e), "bInterfaceSubClass": int64(1), "bInterfaceProtocol": int64(0), "bNumEndpoints": int64(1), "bAlternateSetting": int64(0), "UsbExclusiveOwner": "pid 419, UVCAssistant"}},
					{Properties: map[string]any{"bInterfaceNumber": int64(1), "bInterfaceClass": int64(0x0e), "bInterfaceSubClass": int64(2), "bInterfaceProtocol": int64(0), "bNumEndpoints": int64(1), "bAlternateSetting": int64(1)}, DevNodes: []string{"cu.usbmodem1101"}},
				},
				ConfigDescriptors: [][]byte{camConfig},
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
	if root.NumPorts != 2 {
		t.Errorf("root.NumPorts = %d, want 2", root.NumPorts)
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
	if hub.NumPorts != 4 {
		t.Errorf("hub.NumPorts = %d, want 4", hub.NumPorts)
	}
	if hub.Descriptor == nil || len(hub.Descriptor.Configurations) != 0 || hub.MaxPower != "" {
		t.Errorf("hub without config descriptors: Descriptor = %+v, MaxPower = %q", hub.Descriptor, hub.MaxPower)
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

	dd := cam.Descriptor.Device
	if dd.BCDUSB != 0x0200 || dd.VendorID != 0x046d || dd.ProductID != 0x08e5 || dd.BCDDevice != 0x0011 ||
		dd.MaxPacketSize != 64 || dd.ProductIndex != 2 || dd.SerialNumber != 1 || dd.NumConfigurations != 1 {
		t.Errorf("cam device descriptor = %+v", dd)
	}
	if len(cam.Descriptor.Configurations) != 1 {
		t.Fatalf("cam configurations = %d, want 1", len(cam.Descriptor.Configurations))
	}
	if cam.MaxPower != "500mA" || cam.MaxPowerMilliAmps != 500 {
		t.Errorf("cam power = %q / %d, want 500mA", cam.MaxPower, cam.MaxPowerMilliAmps)
	}
	if got := cam.Interfaces[0]; got.Driver != "pid 419, UVCAssistant" || len(got.Endpoints) != 1 ||
		*got.Endpoints[0] != (Endpoint{Address: 0x83, Attributes: 0x03, MaxPacketSize: 16, Interval: 6, Type: "Interrupt"}) {
		t.Errorf("iface0 driver %q endpoints %+v", got.Driver, got.Endpoints)
	}
	// Interface 1 is on alternate setting 1, whose endpoint is isochronous.
	if got := cam.Interfaces[1]; got.Driver != "" || len(got.Endpoints) != 1 || got.Endpoints[0].Type != "Isoc" ||
		len(got.DevNodes) != 1 || got.DevNodes[0] != "cu.usbmodem1101" {
		t.Errorf("iface1 driver %q endpoints %+v devnodes %v", got.Driver, got.Endpoints, got.DevNodes)
	}
}

// camConfig is a configuration descriptor with two interfaces: interface 0
// with an interrupt IN endpoint, and interface 1 with no endpoints on
// alternate setting 0 and an isochronous IN endpoint on alternate setting 1.
var camConfig = []byte{
	9, 0x02, 50, 0, 2, 1, 0, 0x80, 250, // config: wTotalLength 50, 2 interfaces, value 1, 500mA
	9, 0x04, 0, 0, 1, 0x0e, 1, 0, 0, // interface 0 alt 0
	7, 0x05, 0x83, 0x03, 16, 0, 6, // interrupt IN
	9, 0x04, 1, 0, 0, 0x0e, 2, 0, 0, // interface 1 alt 0
	9, 0x04, 1, 1, 1, 0x0e, 2, 0, 0, // interface 1 alt 1
	7, 0x05, 0x81, 0x05, 0x00, 0x04, 1, // isochronous IN
}

// TestBuildDeviceSuperSpeedPower checks that bMaxPower counts 8mA units at
// SuperSpeed.
func TestBuildDeviceSuperSpeedPower(t *testing.T) {
	d := buildDevice(&iokit.Node{
		Properties: map[string]any{
			"Device Speed": int64(3), "bNumConfigurations": int64(1), "kUSBCurrentConfiguration": int64(1),
		},
		ConfigDescriptors: [][]byte{{9, 0x02, 9, 0, 0, 1, 0, 0x80, 112}},
	}, 0)
	if d.MaxPowerMilliAmps != 896 || d.MaxPower != "896mA" {
		t.Errorf("power = %q / %d, want 896mA", d.MaxPower, d.MaxPowerMilliAmps)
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
