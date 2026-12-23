package usb

import (
	"bytes"
	"fmt"
	"log/slog"

	"golang.org/x/sys/unix"
	"samuelks.com/usb/internal/ugen"
)

// ugenSpeedMbps maps the kernel's speeds to Device.Speed, in Mbit/s. The kernel
// has no value for SuperSpeedPlus and reports it as super.
var ugenSpeedMbps = map[uint8]string{
	ugen.SpeedLow:   "1.5",
	ugen.SpeedFull:  "12",
	ugen.SpeedHigh:  "480",
	ugen.SpeedSuper: "5000",
}

// buildDevices links the devices of every bus into trees and returns the root
// hubs. A device whose hub is missing becomes a root itself.
func buildDevices(nodes []*ugenNode) []*Device {
	type key struct{ bus, index uint8 }
	devs := make(map[key]*Device, len(nodes))
	for _, n := range nodes {
		devs[key{n.info.Bus, n.info.Index}] = buildDevice(n)
	}
	var roots []*Device
	for _, n := range nodes {
		d := devs[key{n.info.Bus, n.info.Index}]
		hub := devs[key{n.info.Bus, n.info.HubIndex}]
		if n.info.HubIndex == 0 || hub == nil || hub == d {
			roots = append(roots, d)
			continue
		}
		hub.Children = append(hub.Children, d)
	}
	return roots
}

func buildDevice(n *ugenNode) *Device {
	info := &n.info
	d := &Device{
		Class:                DeviceClass(info.Class),
		SubClass:             int64(info.SubClass),
		Protocol:             int64(info.Protocol),
		VendorID:             info.VendorNo,
		ProductID:            info.ProductNo,
		Speed:                ugenSpeedMbps[info.Speed],
		NumPorts:             n.numPorts,
		NumInterfaces:        len(n.interfaces),
		BusNum:               int(info.Bus),
		DevNum:               int(info.Index),
		Port:                 int(info.HubPort),
		HostControllerDriver: n.controller,
		DevPath:              n.path,
	}
	if info.HubIndex == 0 {
		d.Port = 1 // root hubs report port 1
	}
	blob := bytes.Join(append([][]byte{n.device}, n.configs...), nil)
	desc, err := DecodeDescriptor(bytes.NewReader(blob))
	if err != nil || desc.Device == nil {
		slog.Warn("usb: failed to decode descriptors", "path", n.path, "err", err)
		return d
	}
	d.Descriptor = desc
	d.USBVersion = bcdToVersion(int(desc.Device.BCDUSB))
	// The kernel makes up a string for the ones the device lacks.
	d.Manufacturer = ugenString(info.Vendor[:], desc.Device.ManufacturerIndex, fmt.Sprintf("vendor 0x%04x", info.VendorNo))
	d.Product = ugenString(info.Product[:], desc.Device.ProductIndex, fmt.Sprintf("product 0x%04x", info.ProductNo))
	d.Serial = ugenString(info.Serial[:], desc.Device.SerialNumber, "")

	active, _ := d.ConfigDescriptorByValue(info.ConfigNo)
	if active == nil {
		return d // not configured
	}
	setActiveConfig(d, active, info.Speed >= ugen.SpeedSuper)
	for i, ci := range active.Interfaces {
		if i >= len(n.interfaces) {
			break
		}
		state := n.interfaces[i]
		if int(state.altIndex) >= len(ci.AltSettings) {
			continue
		}
		alt := ci.AltSettings[state.altIndex]
		d.Interfaces = append(d.Interfaces, &Interface{
			Number:       int(alt.InterfaceNumber),
			Class:        InterfaceClass(alt.InterfaceClass),
			SubClass:     int64(alt.InterfaceSubclass),
			Protocol:     int64(alt.InterfaceProtocol),
			NumEndpoints: int(alt.NumEndpoints),
			Driver:       state.driver,
			Endpoints:    endpointsOf(alt),
			DevNodes:     state.devNodes,
		})
	}
	return d
}

// ugenString returns the C string in b, or "" if the device has no such string:
// its descriptor index is 0 or b holds the kernel's placeholder.
func ugenString(b []byte, index byte, placeholder string) string {
	s := unix.ByteSliceToString(b)
	if index == 0 || s == placeholder {
		return ""
	}
	return s
}
