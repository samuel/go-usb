package usb

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
)

// Standard descriptor type codes (bDescriptorType) handled by DecodeDescriptor.
const (
	descTypeDevice         = 0x01
	descTypeConfig         = 0x02
	descTypeInterface      = 0x04
	descTypeEndpoint       = 0x05
	descTypeInterfaceAssoc = 0x0b
	descTypeSSEPCompanion  = 0x30
)

// Descriptor is the parsed descriptor tree of a device: the device descriptor
// followed by its configurations, each holding interfaces (grouped alternate
// settings), endpoints, and any class/vendor-specific descriptors.
type Descriptor struct {
	Device         *DeviceDescriptor
	Configurations []*ConfigurationDescriptor
}

// DeviceDescriptor is a USB device descriptor.
type DeviceDescriptor struct {
	// BCDUSB is the USB specification version in BCD, e.g. 0x0200 for USB 2.0.
	BCDUSB uint16
	// Class is the device class code: 0x00 to defer to the interfaces, 0xff for
	// vendor specific.
	Class    byte
	Subclass byte
	Protocol byte
	// MaxPacketSize is bMaxPacketSize0, the maximum packet size for endpoint
	// zero: 8, 16, 32, or 64 bytes, or for SuperSpeed an exponent (9 means 512).
	MaxPacketSize byte
	VendorID      uint16
	ProductID     uint16
	// BCDDevice is the vendor-assigned device release number, in BCD.
	BCDDevice uint16
	// ManufacturerIndex is the index of the manufacturer string descriptor.
	ManufacturerIndex byte
	// ProductIndex is the index of the product string descriptor.
	ProductIndex byte
	// SerialNumber is the index of the serial number string descriptor.
	SerialNumber      byte
	NumConfigurations byte
}

// ConfigurationDescriptor is one configuration of a device, with its interfaces.
type ConfigurationDescriptor struct {
	TotalLength        uint16
	NumInterfaces      byte
	ConfigurationValue byte
	// ConfigurationIndex is iConfiguration, the index of the string
	// descriptor naming the configuration, or 0 for none.
	ConfigurationIndex byte
	// Attributes is a bitmask: bit 6 self powered, bit 5 remote wakeup.
	Attributes byte
	// MaxPower is bMaxPower, the maximum power consumption in 2mA units, or 8mA
	// units for SuperSpeed and faster devices.
	MaxPower byte
	// InterfaceAssociations holds the configuration's interface association
	// descriptors.
	InterfaceAssociations []*InterfaceAssociationDescriptor
	// Interfaces groups the alternate settings sharing each interface number.
	Interfaces []*ConfigInterface
	// Extra holds the raw class or vendor specific descriptors appearing before
	// the first interface.
	Extra []byte
}

// ConfigInterface groups the alternate settings that share one interface number.
type ConfigInterface struct {
	AltSettings []*InterfaceDescriptor
}

// Number returns the interface number these alternate settings share.
func (ci *ConfigInterface) Number() byte {
	if len(ci.AltSettings) == 0 {
		return 0
	}
	return ci.AltSettings[0].InterfaceNumber
}

// InterfaceDescriptor is one alternate setting of an interface.
type InterfaceDescriptor struct {
	InterfaceNumber   byte
	AlternateSetting  byte
	NumEndpoints      byte
	InterfaceClass    byte
	InterfaceSubclass byte
	InterfaceProtocol byte
	// InterfaceIndex is iInterface, the index of the string descriptor naming
	// the interface, or 0 for none.
	InterfaceIndex byte
	Endpoints      []*EndpointDescriptor
	// Extra holds the raw class specific descriptors belonging to this
	// interface, e.g. HID (0x21) or CS_INTERFACE (0x24).
	Extra []byte
}

// EndpointDescriptor is a USB endpoint descriptor.
type EndpointDescriptor struct {
	EndpointAddress byte
	Attributes      byte
	MaxPacketSize   uint16
	// Interval is the polling interval for data transfers.
	Interval byte
	// Companion is the SuperSpeed endpoint companion descriptor, if present.
	Companion *EndpointCompanionDescriptor
	// Extra holds the raw class specific descriptors following this endpoint.
	Extra []byte
}

// InterfaceAssociationDescriptor associates a run of interfaces belonging to a
// single function.
type InterfaceAssociationDescriptor struct {
	FirstInterface   byte
	InterfaceCount   byte
	FunctionClass    byte
	FunctionSubClass byte
	FunctionProtocol byte
	FunctionIndex    byte
}

// EndpointCompanionDescriptor carries the additional attributes of a SuperSpeed
// endpoint.
type EndpointCompanionDescriptor struct {
	MaxBurst         byte
	Attributes       byte
	BytesPerInterval uint16
}

// DecodeDescriptor parses a concatenated descriptor blob - the device descriptor
// followed by each configuration's descriptors - into a Descriptor tree.
// Unrecognized class or vendor specific descriptors are kept as raw Extra bytes
// on the innermost enclosing configuration, interface, or endpoint.
//
// See https://www.beyondlogic.org/usbnutshell/usb5.shtml
func DecodeDescriptor(r io.Reader) (*Descriptor, error) {
	br := bufio.NewReader(r)
	des := &Descriptor{}
	var (
		curConfig *ConfigurationDescriptor
		curIface  *InterfaceDescriptor
		curEP     *EndpointDescriptor
	)
	for {
		rec, err := readRecord(br)
		if errors.Is(err, io.EOF) || errors.Is(err, errDescriptorPadding) {
			break
		} else if err != nil {
			return nil, err
		}
		typ := rec[1]
		body := rec[2:]
		switch typ {
		case descTypeDevice:
			if len(body) < 16 {
				return nil, fmt.Errorf("usb: short device descriptor (%d bytes)", len(rec))
			}
			des.Device = &DeviceDescriptor{
				BCDUSB:            binary.LittleEndian.Uint16(body[0:]),
				Class:             body[2],
				Subclass:          body[3],
				Protocol:          body[4],
				MaxPacketSize:     body[5],
				VendorID:          binary.LittleEndian.Uint16(body[6:]),
				ProductID:         binary.LittleEndian.Uint16(body[8:]),
				BCDDevice:         binary.LittleEndian.Uint16(body[10:]),
				ManufacturerIndex: body[12],
				ProductIndex:      body[13],
				SerialNumber:      body[14],
				NumConfigurations: body[15],
			}
		case descTypeConfig:
			if len(body) < 7 {
				return nil, fmt.Errorf("usb: short configuration descriptor (%d bytes)", len(rec))
			}
			curConfig = &ConfigurationDescriptor{
				TotalLength:        binary.LittleEndian.Uint16(body[0:]),
				NumInterfaces:      body[2],
				ConfigurationValue: body[3],
				ConfigurationIndex: body[4],
				Attributes:         body[5],
				MaxPower:           body[6],
			}
			curIface, curEP = nil, nil
			des.Configurations = append(des.Configurations, curConfig)
		case descTypeInterfaceAssoc:
			if len(body) < 6 {
				return nil, fmt.Errorf("usb: short interface association descriptor (%d bytes)", len(rec))
			}
			if curConfig == nil {
				return nil, errors.New("usb: interface association descriptor before configuration")
			}
			curConfig.InterfaceAssociations = append(curConfig.InterfaceAssociations, &InterfaceAssociationDescriptor{
				FirstInterface:   body[0],
				InterfaceCount:   body[1],
				FunctionClass:    body[2],
				FunctionSubClass: body[3],
				FunctionProtocol: body[4],
				FunctionIndex:    body[5],
			})
			// An IAD starts a new function, so class descriptors that follow
			// belong to the configuration until the next interface, not to the
			// previous function's last endpoint.
			curIface, curEP = nil, nil
		case descTypeInterface:
			if len(body) < 7 {
				return nil, fmt.Errorf("usb: short interface descriptor (%d bytes)", len(rec))
			}
			if curConfig == nil {
				return nil, errors.New("usb: interface descriptor before configuration")
			}
			iface := &InterfaceDescriptor{
				InterfaceNumber:   body[0],
				AlternateSetting:  body[1],
				NumEndpoints:      body[2],
				InterfaceClass:    body[3],
				InterfaceSubclass: body[4],
				InterfaceProtocol: body[5],
				InterfaceIndex:    body[6],
			}
			ci := configInterfaceFor(curConfig, iface.InterfaceNumber)
			ci.AltSettings = append(ci.AltSettings, iface)
			curIface, curEP = iface, nil
		case descTypeEndpoint:
			if len(body) < 5 {
				return nil, fmt.Errorf("usb: short endpoint descriptor (%d bytes)", len(rec))
			}
			if curIface == nil {
				return nil, errors.New("usb: endpoint descriptor before interface")
			}
			ep := &EndpointDescriptor{
				EndpointAddress: body[0],
				Attributes:      body[1],
				MaxPacketSize:   binary.LittleEndian.Uint16(body[2:]),
				Interval:        body[4],
			}
			curIface.Endpoints = append(curIface.Endpoints, ep)
			curEP = ep
		case descTypeSSEPCompanion:
			if len(body) < 4 {
				return nil, fmt.Errorf("usb: short endpoint companion descriptor (%d bytes)", len(rec))
			}
			if curEP != nil {
				curEP.Companion = &EndpointCompanionDescriptor{
					MaxBurst:         body[0],
					Attributes:       body[1],
					BytesPerInterval: binary.LittleEndian.Uint16(body[2:]),
				}
			}
		default:
			slog.Debug("Keeping unknown descriptor as extra", "type", typ)
			switch {
			case curEP != nil:
				curEP.Extra = append(curEP.Extra, rec...)
			case curIface != nil:
				curIface.Extra = append(curIface.Extra, rec...)
			case curConfig != nil:
				curConfig.Extra = append(curConfig.Extra, rec...)
			}
		}
	}
	return des, nil
}

// errDescriptorPadding reports a zero bLength, which some devices use to pad a
// descriptor blob out to wTotalLength. It ends the parse rather than failing it.
var errDescriptorPadding = errors.New("usb: descriptor padding")

// readRecord reads one length-prefixed descriptor and returns the whole record,
// including the leading bLength byte.
func readRecord(br *bufio.Reader) ([]byte, error) {
	bLength, err := br.ReadByte()
	if err != nil {
		return nil, err
	}
	if bLength == 0 {
		return nil, errDescriptorPadding
	}
	if bLength < 2 {
		return nil, errors.New("usb: short length while reading descriptor")
	}
	rec := make([]byte, bLength)
	rec[0] = bLength
	if _, err := io.ReadFull(br, rec[1:]); err != nil {
		return nil, fmt.Errorf("usb: truncated descriptor: %w", err)
	}
	return rec, nil
}

// configInterfaceFor returns the ConfigInterface for an interface number,
// creating it on first use.
func configInterfaceFor(cfg *ConfigurationDescriptor, num byte) *ConfigInterface {
	for _, ci := range cfg.Interfaces {
		if ci.Number() == num {
			return ci
		}
	}
	ci := &ConfigInterface{}
	cfg.Interfaces = append(cfg.Interfaces, ci)
	return ci
}
