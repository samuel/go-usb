//go:build darwin || freebsd

package usb

import "fmt"

// The helpers in this file fill a Device from its descriptors, for the systems
// where nothing reports the derived values.

// setActiveConfig fills in the fields that come from the active configuration
// descriptor.
func setActiveConfig(d *Device, active *ConfigurationDescriptor, superSpeed bool) {
	// bMaxPower is in 8mA units at SuperSpeed and above, 2mA below.
	unit := 2
	if superSpeed {
		unit = 8
	}
	d.MaxPowerMilliAmps = int(active.MaxPower) * unit
	d.MaxPower = fmt.Sprintf("%dmA", d.MaxPowerMilliAmps)
	d.NumInterfaces = int(active.NumInterfaces)
}

// endpointsOf converts an alternate setting's endpoint descriptors.
func endpointsOf(alt *InterfaceDescriptor) []*Endpoint {
	var eps []*Endpoint
	for _, ep := range alt.Endpoints {
		eps = append(eps, &Endpoint{
			Address:       ep.EndpointAddress,
			Attributes:    ep.Attributes,
			MaxPacketSize: ep.MaxPacketSize,
			Interval:      ep.Interval,
			Type:          endpointTypeNames[ep.Attributes&0x03],
		})
	}
	return eps
}

// endpointTypeNames maps bmAttributes' transfer type bits to the names sysfs
// uses.
var endpointTypeNames = [4]string{"Control", "Isoc", "Bulk", "Interrupt"}

// bcdToVersion formats a bcdUSB value such as 0x0210 as "2.10", or "" when the
// value is absent.
func bcdToVersion(bcd int) string {
	if bcd == 0 {
		return ""
	}
	return fmt.Sprintf("%x.%02x", (bcd>>8)&0xff, bcd&0xff)
}
