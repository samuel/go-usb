package usb

import (
	"errors"
	"strings"
)

// DeviceClass is a USB device base class code (bDeviceClass).
type DeviceClass byte

// USB defined base class codes. https://www.usb.org/defined-class-codes
//
//nolint:unused // reference set of class codes; not all are used
const (
	classUseInterfaceDescriptors = 0x00
	classAudio                   = 0x01
	classCDCControl              = 0x02
	classHID                     = 0x03
	classPhysical                = 0x05
	classImage                   = 0x06
	classPrinter                 = 0x07
	classMassStorage             = 0x08
	classHub                     = 0x09
	classCDCData                 = 0x0A
	classSmartCard               = 0x0B
	classContentSecurity         = 0x0D
	classVideo                   = 0x0E
	classPersonalHealthcare      = 0x0F
	classAudioVideo              = 0x10
	classBillboard               = 0x11
	classTypeCBridge             = 0x12
	classI3C                     = 0x3C
	classDiagnostic              = 0xDC
	classWirelessController      = 0xE0
	classMiscellaneous           = 0xEF
	classApplicationSpecific     = 0xFE
	classVendorSpecific          = 0xFF
)

// Device is a USB device discovered by enumeration. Fields not available on the
// current platform are left at their zero value; see the package documentation.
type Device struct {
	// Descriptor is the parsed descriptor tree, or nil if it could not be read
	// or decoded.
	Descriptor *Descriptor
	// Class, SubClass, and Protocol are bDeviceClass, bDeviceSubClass, and
	// bDeviceProtocol.
	Class     DeviceClass
	SubClass  int64
	Protocol  int64
	VendorID  uint16
	ProductID uint16
	// Manufacturer, Product, and Serial are the device's own strings, or "" if
	// it has none.
	Manufacturer string
	Product      string
	Serial       string
	// USBVersion is the USB specification version the device complies with,
	// e.g. "2.00".
	USBVersion string
	// Speed is the negotiated bus speed in Mbit/s, e.g. "1.5", "12", "480",
	// "5000".
	Speed string
	// MaxPower is the maximum bus power draw as reported, e.g. "100mA".
	MaxPower string
	// MaxPowerMilliAmps is MaxPower in milliamps, or 0 if unparseable.
	MaxPowerMilliAmps int
	// Wakeup is "enabled" or "disabled", or "" when the device does not support
	// remote wakeup. It is always "" on macOS and FreeBSD.
	Wakeup string
	// NumPorts is the number of downstream ports of a hub, or 0.
	NumPorts int
	// NumInterfaces is the number of interfaces in the active configuration.
	NumInterfaces int
	// BusNum is the bus number and DevNum the device's address on that bus.
	BusNum int
	DevNum int
	// Port is the port number on the parent hub the device is attached to; 1 for
	// root hubs.
	Port int
	// HostControllerDriver is the host controller's driver, e.g. "xhci_hcd". Set
	// only for root hubs.
	HostControllerDriver string
	// DevPath identifies the device to Open.
	DevPath string

	// Interfaces holds the interfaces of the active configuration.
	Interfaces []*Interface
	// Children holds the devices attached to this one's downstream ports.
	Children []*Device
}

// InterfaceClass is a USB interface class code (bInterfaceClass).
type InterfaceClass int

// Interface is one interface of a device's active configuration.
type Interface struct {
	Number       int
	Class        InterfaceClass
	SubClass     int64
	Protocol     int64
	NumEndpoints int
	// Driver is the name of the bound kernel driver, or "" if none.
	Driver string
	// Endpoints holds the interface's endpoints as the kernel reports them.
	Endpoints []*Endpoint
	// DevNodes lists the device nodes the bound driver exposes for this
	// interface, e.g. "ttyUSB0", "sound/card1", "input/input7".
	DevNodes []string
}

// Endpoint is the kernel's view of one endpoint of an interface. It complements
// the descriptor-tree EndpointDescriptor.
type Endpoint struct {
	// Address is bEndpointAddress: bits 0-3 the endpoint number, bit 7 the
	// direction (0x80 = IN).
	Address byte
	// Attributes is bmAttributes; the low two bits are the transfer type.
	Attributes byte
	// MaxPacketSize is wMaxPacketSize in bytes, including the multiplier bits.
	MaxPacketSize uint16
	// Interval is bInterval, the polling interval in frame/microframe units.
	Interval byte
	// Type is the transfer type: "Control", "Isoc", "Bulk", or "Interrupt".
	Type string
}

// ErrConfigNotFound is returned when no matching configuration descriptor
// exists.
var ErrConfigNotFound = errors.New("usb: configuration descriptor not found")

// ConfigDescriptor returns the configuration descriptor at index.
func (d *Device) ConfigDescriptor(index int) (*ConfigurationDescriptor, error) {
	if d.Descriptor == nil || index < 0 || index >= len(d.Descriptor.Configurations) {
		return nil, ErrConfigNotFound
	}
	return d.Descriptor.Configurations[index], nil
}

// ConfigDescriptorByValue returns the configuration descriptor whose
// bConfigurationValue matches value.
func (d *Device) ConfigDescriptorByValue(value uint8) (*ConfigurationDescriptor, error) {
	if d.Descriptor == nil {
		return nil, ErrConfigNotFound
	}
	for _, c := range d.Descriptor.Configurations {
		if c.ConfigurationValue == value {
			return c, nil
		}
	}
	return nil, ErrConfigNotFound
}

// NameSource looks up human-readable vendor and product names, returning ""
// for an unknown ID. *usbids.IDs and *usbids.HWDB implement it.
type NameSource interface {
	Vendor(vid uint16) string
	Product(vid, pid uint16) string
}

// Name returns a human-readable "vendor product" name for the device. The
// vendor and product are resolved separately, as usbutils does: each comes from
// the first source that knows it, falling back to the device's own
// manufacturer or product string. So a database that knows only the vendor
// still yields the device's own product string. Nil sources are skipped; the
// result is "" when nothing is known.
func (d *Device) Name(sources ...NameSource) string {
	vendor := firstName(sources, func(s NameSource) string { return s.Vendor(d.VendorID) }, d.Manufacturer)
	product := firstName(sources, func(s NameSource) string { return s.Product(d.VendorID, d.ProductID) }, d.Product)
	return strings.TrimSpace(vendor + " " + product)
}

// firstName returns the first non-empty lookup result among sources, or
// fallback trimmed of spaces.
func firstName(sources []NameSource, lookup func(NameSource) string, fallback string) string {
	for _, src := range sources {
		if src == nil {
			continue
		}
		if name := lookup(src); name != "" {
			return name
		}
	}
	return strings.TrimSpace(fallback)
}
