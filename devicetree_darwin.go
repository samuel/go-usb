package usb

import (
	"fmt"

	"samuelks.com/usb/internal/iokit"
)

// macSpeedMbps maps the IOKit "Device Speed" property to Device.Speed, in
// Mbit/s.
var macSpeedMbps = map[int64]string{
	0: "1.5",   // low
	1: "12",    // full
	2: "480",   // high
	3: "5000",  // super
	4: "10000", // super-plus (gen2)
	5: "20000", // super-plus gen2x2
}

// buildDevices converts the IOKit node tree into a Device tree. Each host
// controller becomes a synthesized root-hub Device whose children are the devices
// attached to it.
func buildDevices(roots []*iokit.Node) []*Device {
	var out []*Device
	for _, c := range roots {
		out = append(out, buildController(c))
	}
	return out
}

// buildController synthesizes a root-hub Device for a host controller node.
func buildController(c *iokit.Node) *Device {
	loc := propUint32(c.Properties, "locationID")
	d := &Device{
		Class:                classHub,
		HostControllerDriver: c.ClassName,
		BusNum:               busFromLocationID(loc),
		Port:                 1, // root hubs report port 1
		Speed:                speedString(c.Properties),
	}
	for _, child := range c.Children {
		d.Children = append(d.Children, buildDevice(child, d.BusNum))
	}
	d.NumPorts = len(d.Children)
	return d
}

// buildDevice converts an IOUSBHostDevice node (and its subtree) to a Device.
func buildDevice(n *iokit.Node, busNum int) *Device {
	p := n.Properties
	loc := propUint32(p, "locationID")
	d := &Device{
		Class:        DeviceClass(propInt(p, "bDeviceClass")),
		SubClass:     propInt64(p, "bDeviceSubClass"),
		Protocol:     propInt64(p, "bDeviceProtocol"),
		VendorID:     uint16(propInt(p, "idVendor")),
		ProductID:    uint16(propInt(p, "idProduct")),
		Manufacturer: propString(p, "USB Vendor Name"),
		Product:      propString(p, "USB Product Name"),
		Serial:       propString(p, "USB Serial Number"),
		USBVersion:   bcdToVersion(propInt(p, "bcdUSB")),
		Speed:        speedString(p),
		BusNum:       busNum,
		DevNum:       propInt(p, "USB Address"),
		Port:         portFromLocationID(loc),
		// There is no device node on macOS, so DevPath encodes the locationID,
		// which Open uses to re-find the IOKit service.
		DevPath: fmt.Sprintf("iokit://%d", loc),
	}
	for _, ip := range n.Interfaces {
		d.Interfaces = append(d.Interfaces, buildInterface(ip))
	}
	if d.NumInterfaces == 0 {
		d.NumInterfaces = len(d.Interfaces)
	}
	for _, child := range n.Children {
		d.Children = append(d.Children, buildDevice(child, busNum))
	}
	// A device with downstream children is a hub. IOKit does not report its port
	// count, so approximate it with the number of connected children.
	if len(d.Children) > 0 {
		d.NumPorts = len(d.Children)
	}
	return d
}

// buildInterface converts an IOUSBHostInterface property map to an Interface.
// Endpoints are left empty: IOKit does not expose them as registry entries.
func buildInterface(p map[string]any) *Interface {
	return &Interface{
		Number:       propInt(p, "bInterfaceNumber"),
		Class:        InterfaceClass(propInt(p, "bInterfaceClass")),
		SubClass:     propInt64(p, "bInterfaceSubClass"),
		Protocol:     propInt64(p, "bInterfaceProtocol"),
		NumEndpoints: propInt(p, "bNumEndpoints"),
	}
}

// speedString maps the "Device Speed" property to a Mbit/s string, or "" when it
// is absent or unknown.
func speedString(p map[string]any) string {
	v, ok := p["Device Speed"]
	if !ok {
		return ""
	}
	n, ok := v.(int64)
	if !ok {
		return ""
	}
	return macSpeedMbps[n]
}

// busFromLocationID extracts the bus number, the high byte of the locationID.
func busFromLocationID(loc uint32) int {
	return int(loc >> 24)
}

// portFromLocationID extracts a device's port on its parent hub. The low 24 bits
// of the locationID hold the port chain as nibbles from the root downward, padded
// with zeros on the right, so the device's own port is the last nonzero nibble.
// A controller or root, whose chain is all zeros, gives 0.
func portFromLocationID(loc uint32) int {
	chain := loc & 0x00ffffff
	port := 0
	for shift := 20; shift >= 0; shift -= 4 {
		if n := (chain >> uint(shift)) & 0xf; n != 0 {
			port = int(n)
		}
	}
	return port
}

// bcdToVersion formats a bcdUSB value such as 0x0210 as "2.10", or "" when the
// value is absent.
func bcdToVersion(bcd int) string {
	if bcd == 0 {
		return ""
	}
	return fmt.Sprintf("%x.%02x", (bcd>>8)&0xff, bcd&0xff)
}

func propInt64(p map[string]any, key string) int64 {
	if v, ok := p[key].(int64); ok {
		return v
	}
	return 0
}

func propInt(p map[string]any, key string) int {
	return int(propInt64(p, key))
}

func propUint32(p map[string]any, key string) uint32 {
	return uint32(propInt64(p, key))
}

func propString(p map[string]any, key string) string {
	if v, ok := p[key].(string); ok {
		return v
	}
	return ""
}
