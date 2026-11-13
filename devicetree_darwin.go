package usb

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"log/slog"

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
	d.NumPorts = c.NumPorts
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
	d.Descriptor = buildDescriptor(p, n.ConfigDescriptors)
	active, _ := d.ConfigDescriptorByValue(uint8(propInt(p, "kUSBCurrentConfiguration")))
	if active != nil {
		// bMaxPower is in 8mA units at SuperSpeed and above, 2mA below.
		unit := 2
		if propInt(p, "Device Speed") >= 3 {
			unit = 8
		}
		d.MaxPowerMilliAmps = int(active.MaxPower) * unit
		d.MaxPower = fmt.Sprintf("%dmA", d.MaxPowerMilliAmps)
		d.NumInterfaces = int(active.NumInterfaces)
	}
	for _, in := range n.Interfaces {
		d.Interfaces = append(d.Interfaces, buildInterface(in, active))
	}
	if d.NumInterfaces == 0 {
		d.NumInterfaces = len(d.Interfaces)
	}
	for _, child := range n.Children {
		d.Children = append(d.Children, buildDevice(child, busNum))
	}
	d.NumPorts = n.NumPorts
	return d
}

// buildDescriptor builds the device's descriptor tree from its device
// descriptor fields, which the registry holds as properties, followed by its
// configuration descriptors. It returns nil if the result does not decode.
func buildDescriptor(p map[string]any, configs [][]byte) *Descriptor {
	blob := []byte{
		18, 0x01, // bLength, bDescriptorType DEVICE
		0, 0, // bcdUSB
		byte(propInt(p, "bDeviceClass")),
		byte(propInt(p, "bDeviceSubClass")),
		byte(propInt(p, "bDeviceProtocol")),
		byte(propInt(p, "bMaxPacketSize0")),
		0, 0, 0, 0, 0, 0, // idVendor, idProduct, bcdDevice
		byte(propInt(p, "iManufacturer")),
		byte(propInt(p, "iProduct")),
		byte(propInt(p, "iSerialNumber")),
		byte(propInt(p, "bNumConfigurations")),
	}
	binary.LittleEndian.PutUint16(blob[2:], uint16(propInt(p, "bcdUSB")))
	binary.LittleEndian.PutUint16(blob[8:], uint16(propInt(p, "idVendor")))
	binary.LittleEndian.PutUint16(blob[10:], uint16(propInt(p, "idProduct")))
	binary.LittleEndian.PutUint16(blob[12:], uint16(propInt(p, "bcdDevice")))
	for _, c := range configs {
		blob = append(blob, c...)
	}
	desc, err := DecodeDescriptor(bytes.NewReader(blob))
	if err != nil {
		slog.Warn("usb: failed to decode descriptors", "locationID", propInt(p, "locationID"), "err", err)
		return nil
	}
	return desc
}

// buildInterface converts an IOUSBHostInterface node to an Interface, taking
// its endpoints from the active configuration descriptor, when known. Driver
// is the client holding the interface open: a driver's name or "pid N, name".
func buildInterface(n iokit.InterfaceNode, active *ConfigurationDescriptor) *Interface {
	p := n.Properties
	in := &Interface{
		Number:       propInt(p, "bInterfaceNumber"),
		Class:        InterfaceClass(propInt(p, "bInterfaceClass")),
		SubClass:     propInt64(p, "bInterfaceSubClass"),
		Protocol:     propInt64(p, "bInterfaceProtocol"),
		NumEndpoints: propInt(p, "bNumEndpoints"),
		Driver:       propString(p, "UsbExclusiveOwner"),
		DevNodes:     n.DevNodes,
	}
	if alt := altSetting(active, in.Number, propInt(p, "bAlternateSetting")); alt != nil {
		for _, ep := range alt.Endpoints {
			in.Endpoints = append(in.Endpoints, &Endpoint{
				Address:       ep.EndpointAddress,
				Attributes:    ep.Attributes,
				MaxPacketSize: ep.MaxPacketSize,
				Interval:      ep.Interval,
				Type:          endpointTypeNames[ep.Attributes&0x03],
			})
		}
	}
	return in
}

// endpointTypeNames maps bmAttributes' transfer type bits to the names sysfs
// uses.
var endpointTypeNames = [4]string{"Control", "Isoc", "Bulk", "Interrupt"}

// altSetting returns the given alternate setting of an interface in cfg, or nil.
func altSetting(cfg *ConfigurationDescriptor, number, alt int) *InterfaceDescriptor {
	if cfg == nil {
		return nil
	}
	for _, ci := range cfg.Interfaces {
		for _, a := range ci.AltSettings {
			if int(a.InterfaceNumber) == number && int(a.AlternateSetting) == alt {
				return a
			}
		}
	}
	return nil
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
