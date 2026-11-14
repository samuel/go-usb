package usb

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"unicode/utf16"
)

const (
	// reqGetDescriptor is the standard GET_DESCRIPTOR request (bRequest).
	reqGetDescriptor = 0x06
	// reqDirIn is the bmRequestType for a standard device-to-host request.
	reqDirIn = 0x80
)

// Descriptor type codes for descriptors fetched over a control transfer.
const (
	descTypeString           = 0x03
	descTypeBOS              = 0x0f
	descTypeDeviceCapability = 0x10
)

// maxStringDescriptor is the wLength used to read a string descriptor: the
// largest bLength can express. Some devices stall a request for 256.
const maxStringDescriptor = 255

// StringDescriptor reads the string descriptor at index in the given language
// and returns it decoded from UTF-16LE.
func (h *DeviceHandle) StringDescriptor(ctx context.Context, index uint8, langID uint16) (string, error) {
	var buf [maxStringDescriptor]byte
	n, err := h.ControlTransfer(ctx, reqDirIn, reqGetDescriptor, uint16(descTypeString)<<8|uint16(index), langID, buf[:])
	if err != nil {
		return "", fmt.Errorf("usb: failed to read string descriptor %d: %w", index, err)
	}
	return decodeStringDescriptor(buf[:n])
}

// StringDescriptorASCII reads the string descriptor at index using the device's
// first supported language. It returns "" for index 0 (no string). Despite the
// name, taken from libusb, it returns the full decoded string, not only ASCII.
func (h *DeviceHandle) StringDescriptorASCII(ctx context.Context, index uint8) (string, error) {
	if index == 0 {
		return "", nil
	}
	// Descriptor 0 holds the array of supported language IDs.
	var buf [maxStringDescriptor]byte
	n, err := h.ControlTransfer(ctx, reqDirIn, reqGetDescriptor, uint16(descTypeString)<<8, 0, buf[:])
	if err != nil {
		return "", fmt.Errorf("usb: failed to read language IDs: %w", err)
	}
	var langID uint16
	if n >= 4 {
		langID = binary.LittleEndian.Uint16(buf[2:])
	}
	return h.StringDescriptor(ctx, index, langID)
}

// ManufacturerString reads the manufacturer string from the device, or "" if the
// device descriptor has no manufacturer string index.
func (h *DeviceHandle) ManufacturerString(ctx context.Context) (string, error) {
	return h.deviceString(ctx, func(d *DeviceDescriptor) uint8 { return d.ManufacturerIndex })
}

// ProductString reads the product string from the device, or "" if none.
func (h *DeviceHandle) ProductString(ctx context.Context) (string, error) {
	return h.deviceString(ctx, func(d *DeviceDescriptor) uint8 { return d.ProductIndex })
}

// SerialNumberString reads the serial number string from the device, or "" if none.
func (h *DeviceHandle) SerialNumberString(ctx context.Context) (string, error) {
	return h.deviceString(ctx, func(d *DeviceDescriptor) uint8 { return d.SerialNumber })
}

func (h *DeviceHandle) deviceString(ctx context.Context, indexOf func(*DeviceDescriptor) uint8) (string, error) {
	if h.dev == nil || h.dev.Descriptor == nil || h.dev.Descriptor.Device == nil {
		return "", errors.New("usb: device descriptor unavailable")
	}
	return h.StringDescriptorASCII(ctx, indexOf(h.dev.Descriptor.Device))
}

// decodeStringDescriptor decodes a USB string descriptor (bLength, type 0x03,
// then UTF-16LE code units) into a Go string.
func decodeStringDescriptor(b []byte) (string, error) {
	if len(b) < 2 {
		return "", errors.New("usb: short string descriptor")
	}
	if b[1] != descTypeString {
		return "", fmt.Errorf("usb: unexpected descriptor type %#x, want string", b[1])
	}
	length := min(int(b[0]), len(b))
	if length < 2 {
		return "", fmt.Errorf("usb: invalid string descriptor length %d", b[0])
	}
	data := b[2:length]
	data = data[:len(data)-len(data)%2] // drop a trailing odd byte, if any
	units := make([]uint16, len(data)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(data[i*2:])
	}
	return string(utf16.Decode(units)), nil
}

// ActiveConfigDescriptor returns the descriptor of the device's currently active
// configuration.
func (h *DeviceHandle) ActiveConfigDescriptor(ctx context.Context) (*ConfigurationDescriptor, error) {
	value, err := h.ActiveConfiguration(ctx)
	if err != nil {
		return nil, err
	}
	if h.dev == nil {
		return nil, ErrConfigNotFound
	}
	return h.dev.ConfigDescriptorByValue(uint8(value))
}

// bDevCapabilityType values found in a BOS device-capability descriptor.
const (
	capTypeUSB2Ext        = 0x02
	capTypeSuperSpeed     = 0x03
	capTypeContainerID    = 0x04
	capTypeSuperSpeedPlus = 0x0a
)

// BOSDescriptor is the parsed Binary Object Store descriptor: its list of device
// capability descriptors.
type BOSDescriptor struct {
	DeviceCapabilities []DeviceCapability
}

// DeviceCapability is a single device capability descriptor from the BOS. Data
// always holds the raw bytes; for the common capability types the payload is
// also decoded into the matching typed field, which is nil when the type is
// unrecognized or the payload is too short.
type DeviceCapability struct {
	// Type is the bDevCapabilityType.
	Type byte
	// Data holds the capability-specific bytes following bDevCapabilityType.
	Data []byte

	// USB2Ext is set when Type is 0x02 (USB 2.0 Extension).
	USB2Ext *USB20ExtensionCapability
	// SuperSpeed is set when Type is 0x03 (SuperSpeed USB).
	SuperSpeed *SuperSpeedCapability
	// ContainerID is set when Type is 0x04 (Container ID).
	ContainerID *ContainerIDCapability
	// SuperSpeedPlus is set when Type is 0x0a (SuperSpeedPlus).
	SuperSpeedPlus *SuperSpeedPlusCapability
}

// USB20ExtensionCapability is the decoded payload of a USB 2.0 Extension
// capability.
type USB20ExtensionCapability struct {
	// Attributes is the bmAttributes bitmap.
	Attributes uint32
	// LPMSupported reports Link Power Management support (bmAttributes bit 1).
	LPMSupported bool
}

// SuperSpeedCapability is the decoded payload of a SuperSpeed USB capability.
type SuperSpeedCapability struct {
	// Attributes is bmAttributes; bit 1 reports Latency Tolerance Messaging.
	Attributes byte
	// SpeedsSupported is the wSpeedsSupported bitmap: bit0 low, bit1 full,
	// bit2 high, bit3 SuperSpeed.
	SpeedsSupported uint16
	// FunctionalitySupport is the lowest speed (as a SpeedsSupported bit index)
	// at which all functionality is available.
	FunctionalitySupport byte
	// U1ExitLatency is the U1 device exit latency in microseconds.
	U1ExitLatency byte
	// U2ExitLatency is the U2 device exit latency in microseconds.
	U2ExitLatency uint16
}

// ContainerIDCapability is a 128-bit UUID identifying the physical device across
// its USB 2.0 and USB 3.0 personalities.
type ContainerIDCapability struct {
	// ContainerID is the 16-byte UUID.
	ContainerID [16]byte
}

// SuperSpeedPlusCapability is the decoded payload of a SuperSpeedPlus
// capability.
type SuperSpeedPlusCapability struct {
	// Attributes is the bmAttributes bitmap: bits 0-4 hold the sublink speed
	// attribute count minus one, bits 5-8 the sublink speed ID count minus one.
	Attributes uint32
	// FunctionalitySupport is the wFunctionalitySupport field.
	FunctionalitySupport uint16
	// SublinkAttributes holds one entry per sublink speed attribute.
	SublinkAttributes []SublinkSpeedAttribute
}

// SublinkSpeedAttribute is one sublink speed attribute of a SuperSpeedPlus
// capability.
type SublinkSpeedAttribute struct {
	// Raw is the unparsed 32-bit attribute.
	Raw uint32
	// SSID is the Sublink Speed Attribute ID (bits 0-3).
	SSID uint8
	// LaneSpeedExponent is the LSE (bits 4-5): 0 bps, 1 Kbps, 2 Mbps, 3 Gbps.
	LaneSpeedExponent uint8
	// SublinkType is the ST field (bits 6-7).
	SublinkType uint8
	// LinkProtocol is the LP field (bits 14-15): 0 SuperSpeed, 1 SuperSpeedPlus.
	LinkProtocol uint8
	// LaneSpeedMantissa is the LSM (bits 16-31).
	LaneSpeedMantissa uint16
}

// decodeUSB20Extension decodes the bytes after bDevCapabilityType, returning nil
// if the payload is too short.
func decodeUSB20Extension(data []byte) *USB20ExtensionCapability {
	if len(data) < 4 {
		return nil
	}
	attrs := binary.LittleEndian.Uint32(data)
	return &USB20ExtensionCapability{
		Attributes:   attrs,
		LPMSupported: attrs&(1<<1) != 0,
	}
}

// decodeSuperSpeed returns nil if the payload is too short.
func decodeSuperSpeed(data []byte) *SuperSpeedCapability {
	if len(data) < 7 {
		return nil
	}
	return &SuperSpeedCapability{
		Attributes:           data[0],
		SpeedsSupported:      binary.LittleEndian.Uint16(data[1:]),
		FunctionalitySupport: data[3],
		U1ExitLatency:        data[4],
		U2ExitLatency:        binary.LittleEndian.Uint16(data[5:]),
	}
}

// decodeContainerID returns nil if the payload is too short.
func decodeContainerID(data []byte) *ContainerIDCapability {
	if len(data) < 17 {
		return nil
	}
	c := &ContainerIDCapability{}
	copy(c.ContainerID[:], data[1:17])
	return c
}

// decodeSuperSpeedPlus returns nil if the payload is too short. A truncated
// sublink attribute table stops at the last whole entry.
func decodeSuperSpeedPlus(data []byte) *SuperSpeedPlusCapability {
	// bReserved(1) + bmAttributes(4) + wFunctionalitySupport(2) + wReserved(2).
	if len(data) < 9 {
		return nil
	}
	attrs := binary.LittleEndian.Uint32(data[1:])
	c := &SuperSpeedPlusCapability{
		Attributes:           attrs,
		FunctionalitySupport: binary.LittleEndian.Uint16(data[5:]),
	}
	count := int(attrs&0x1f) + 1
	for i := range count {
		off := 9 + i*4
		if off+4 > len(data) {
			break
		}
		raw := binary.LittleEndian.Uint32(data[off:])
		c.SublinkAttributes = append(c.SublinkAttributes, SublinkSpeedAttribute{
			Raw:               raw,
			SSID:              uint8(raw & 0x0f),
			LaneSpeedExponent: uint8((raw >> 4) & 0x03),
			SublinkType:       uint8((raw >> 6) & 0x03),
			LinkProtocol:      uint8((raw >> 14) & 0x03),
			LaneSpeedMantissa: uint16(raw >> 16),
		})
	}
	return c
}

// BOSDescriptor reads and parses the device's Binary Object Store descriptor.
func (h *DeviceHandle) BOSDescriptor(ctx context.Context) (*BOSDescriptor, error) {
	// Read the header first to learn wTotalLength.
	var hdr [5]byte
	n, err := h.ControlTransfer(ctx, reqDirIn, reqGetDescriptor, uint16(descTypeBOS)<<8, 0, hdr[:])
	if err != nil {
		return nil, fmt.Errorf("usb: failed to read BOS header: %w", err)
	}
	if n < len(hdr) {
		return nil, fmt.Errorf("usb: short BOS header: read %d of %d bytes", n, len(hdr))
	}
	if hdr[1] != descTypeBOS {
		return nil, fmt.Errorf("usb: unexpected descriptor type %#x, want BOS", hdr[1])
	}
	total := int(binary.LittleEndian.Uint16(hdr[2:]))
	if total < len(hdr) {
		return nil, fmt.Errorf("usb: invalid BOS wTotalLength %d", total)
	}
	buf := make([]byte, total)
	n, err = h.ControlTransfer(ctx, reqDirIn, reqGetDescriptor, uint16(descTypeBOS)<<8, 0, buf)
	if err != nil {
		return nil, fmt.Errorf("usb: failed to read BOS: %w", err)
	}
	// Parse only what the device returned; the rest of buf is zero padding.
	return parseBOS(buf[:n])
}

// parseBOS decodes a BOS descriptor: the 5-byte header followed by its device
// capability records. A truncated or malformed record ends the parse; records
// before it are kept.
func parseBOS(buf []byte) (*BOSDescriptor, error) {
	const hdrLen = 5
	if len(buf) < hdrLen {
		return nil, fmt.Errorf("usb: short BOS descriptor: %d bytes", len(buf))
	}
	if buf[1] != descTypeBOS {
		return nil, fmt.Errorf("usb: unexpected descriptor type %#x, want BOS", buf[1])
	}
	bos := &BOSDescriptor{}
	for off := hdrLen; off+2 <= len(buf); {
		recLen := int(buf[off])
		if recLen < 3 || off+recLen > len(buf) {
			break
		}
		if buf[off+1] == descTypeDeviceCapability {
			dc := DeviceCapability{
				Type: buf[off+2],
				Data: append([]byte(nil), buf[off+3:off+recLen]...),
			}
			switch dc.Type {
			case capTypeUSB2Ext:
				dc.USB2Ext = decodeUSB20Extension(dc.Data)
			case capTypeSuperSpeed:
				dc.SuperSpeed = decodeSuperSpeed(dc.Data)
			case capTypeContainerID:
				dc.ContainerID = decodeContainerID(dc.Data)
			case capTypeSuperSpeedPlus:
				dc.SuperSpeedPlus = decodeSuperSpeedPlus(dc.Data)
			}
			bos.DeviceCapabilities = append(bos.DeviceCapabilities, dc)
		}
		off += recLen
	}
	return bos, nil
}
