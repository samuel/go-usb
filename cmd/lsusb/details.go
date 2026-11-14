package main

import (
	"samuelks.com/usb"
)

// printDescriptor prints a device's descriptor tree: the device descriptor,
// then each configuration with its interface associations, alternate
// settings, and endpoints.
func printDescriptor(w *errWriter, desc *usb.Descriptor) {
	if dd := desc.Device; dd != nil {
		w.printf("Device descriptor:\n")
		w.printf("  bcdUSB %x.%02x, class %02x/%02x/%02x, bMaxPacketSize0 %d\n",
			dd.BCDUSB>>8, dd.BCDUSB&0xff, dd.Class, dd.Subclass, dd.Protocol, dd.MaxPacketSize)
		w.printf("  idVendor %#04x, idProduct %#04x, bcdDevice %x.%02x\n",
			dd.VendorID, dd.ProductID, dd.BCDDevice>>8, dd.BCDDevice&0xff)
		w.printf("  iManufacturer %d, iProduct %d, iSerialNumber %d, %d configuration(s)\n",
			dd.ManufacturerIndex, dd.ProductIndex, dd.SerialNumber, dd.NumConfigurations)
	}
	for _, c := range desc.Configurations {
		w.printf("Configuration %d: iConfiguration %d, %d interface(s), bmAttributes %#02x, bMaxPower %d\n",
			c.ConfigurationValue, c.ConfigurationIndex, c.NumInterfaces, c.Attributes, c.MaxPower)
		for _, a := range c.InterfaceAssociations {
			w.printf("  Interface association: interfaces %d-%d, function %02x/%02x/%02x\n",
				a.FirstInterface, int(a.FirstInterface)+int(a.InterfaceCount)-1,
				a.FunctionClass, a.FunctionSubClass, a.FunctionProtocol)
		}
		for _, ci := range c.Interfaces {
			for _, alt := range ci.AltSettings {
				w.printf("  Interface %d alt %d: class %02x/%02x/%02x, iInterface %d, %d endpoint(s)",
					alt.InterfaceNumber, alt.AlternateSetting, alt.InterfaceClass,
					alt.InterfaceSubclass, alt.InterfaceProtocol, alt.InterfaceIndex, alt.NumEndpoints)
				if len(alt.Extra) != 0 {
					w.printf(", %d bytes class-specific", len(alt.Extra))
				}
				w.printf("\n")
				for _, ep := range alt.Endpoints {
					w.printf("    Endpoint %#02x %s %s, wMaxPacketSize %#04x, bInterval %d",
						ep.EndpointAddress, endpointDir(ep.EndpointAddress), endpointTypeName(ep.Attributes),
						ep.MaxPacketSize, ep.Interval)
					if cp := ep.Companion; cp != nil {
						w.printf(", SuperSpeed bMaxBurst %d bmAttributes %#02x wBytesPerInterval %d",
							cp.MaxBurst, cp.Attributes, cp.BytesPerInterval)
					}
					w.printf("\n")
				}
			}
		}
	}
}

// printBOS prints the device's BOS capability descriptors, decoding the common
// types and printing raw bytes for the rest.
func printBOS(w *errWriter, bos *usb.BOSDescriptor) {
	if len(bos.DeviceCapabilities) == 0 {
		return
	}
	w.printf("BOS device capabilities:\n")
	for _, c := range bos.DeviceCapabilities {
		switch {
		case c.USB2Ext != nil:
			w.printf("  USB 2.0 Extension: LPM=%t bmAttributes=%#x\n", c.USB2Ext.LPMSupported, c.USB2Ext.Attributes)
		case c.SuperSpeed != nil:
			w.printf("  SuperSpeed: speeds=%#x U1exit=%dus U2exit=%dus\n", c.SuperSpeed.SpeedsSupported, c.SuperSpeed.U1ExitLatency, c.SuperSpeed.U2ExitLatency)
		case c.ContainerID != nil:
			w.printf("  Container ID: %x\n", c.ContainerID.ContainerID)
		case c.SuperSpeedPlus != nil:
			w.printf("  SuperSpeedPlus: %d sublink attribute(s)\n", len(c.SuperSpeedPlus.SublinkAttributes))
			for i, a := range c.SuperSpeedPlus.SublinkAttributes {
				w.printf("    [%d] SSID=%d LSE=%d ST=%d LP=%d mantissa=%d\n", i, a.SSID, a.LaneSpeedExponent, a.SublinkType, a.LinkProtocol, a.LaneSpeedMantissa)
			}
		default:
			w.printf("  Type=%#x raw=%x\n", c.Type, c.Data)
		}
	}
}

// orNone returns s, or "[none]" when it is empty.
func orNone(s string) string {
	if s == "" {
		return "[none]"
	}
	return s
}
