package usb

import (
	"bytes"
	"slices"
	"testing"
)

// uasBlob is the real descriptor blob of a SABRENT USB-SATA bridge (152d:1561).
// Interface 0 has two alternate settings: alt 0 is Bulk-Only mass storage with 2
// endpoints, alt 1 is UAS with 4 endpoints, each followed by a class-specific
// pipe-usage descriptor.
var uasBlob = []byte{
	// device descriptor
	0x12, 0x01, 0x10, 0x02, 0x00, 0x00, 0x00, 0x40, 0x2d, 0x15, 0x61, 0x15, 0x04, 0x01, 0x01, 0x02, 0x03, 0x01,
	// configuration (wTotalLength=0x55)
	0x09, 0x02, 0x55, 0x00, 0x01, 0x01, 0x00, 0xc0, 0x0f,
	// interface 0, alt 0 (mass storage, 2 endpoints)
	0x09, 0x04, 0x00, 0x00, 0x02, 0x08, 0x06, 0x50, 0x00,
	0x07, 0x05, 0x81, 0x02, 0x00, 0x02, 0x00,
	0x07, 0x05, 0x02, 0x02, 0x00, 0x02, 0x00,
	// interface 0, alt 1 (UAS, 4 endpoints each with a 04 24 0X 00 extra)
	0x09, 0x04, 0x00, 0x01, 0x04, 0x08, 0x06, 0x62, 0x00,
	0x07, 0x05, 0x01, 0x02, 0x00, 0x02, 0x00,
	0x04, 0x24, 0x01, 0x00,
	0x07, 0x05, 0x82, 0x02, 0x00, 0x02, 0x00,
	0x04, 0x24, 0x02, 0x00,
	0x07, 0x05, 0x83, 0x02, 0x00, 0x02, 0x00,
	0x04, 0x24, 0x03, 0x00,
	0x07, 0x05, 0x04, 0x02, 0x00, 0x02, 0x00,
	0x04, 0x24, 0x04, 0x00,
}

func TestDecodeDescriptorUAS(t *testing.T) {
	des, err := DecodeDescriptor(bytes.NewReader(uasBlob))
	if err != nil {
		t.Fatal(err)
	}

	if des.Device == nil {
		t.Fatal("no device descriptor")
	}
	if des.Device.VendorID != 0x152d || des.Device.ProductID != 0x1561 {
		t.Errorf("VID:PID = %04x:%04x, want 152d:1561", des.Device.VendorID, des.Device.ProductID)
	}
	if des.Device.BCDUSB != 0x0210 {
		t.Errorf("BCDUSB = %#04x, want 0x0210", des.Device.BCDUSB)
	}
	if des.Device.ManufacturerIndex != 1 || des.Device.ProductIndex != 2 || des.Device.SerialNumber != 3 {
		t.Errorf("string indices = %d/%d/%d, want 1/2/3", des.Device.ManufacturerIndex, des.Device.ProductIndex, des.Device.SerialNumber)
	}

	if len(des.Configurations) != 1 {
		t.Fatalf("configs = %d, want 1", len(des.Configurations))
	}
	cfg := des.Configurations[0]
	if cfg.TotalLength != 0x55 || cfg.ConfigurationValue != 1 {
		t.Errorf("config TotalLength=%d value=%d, want 85/1", cfg.TotalLength, cfg.ConfigurationValue)
	}
	if len(cfg.Interfaces) != 1 {
		t.Fatalf("logical interfaces = %d, want 1 (alt settings must group)", len(cfg.Interfaces))
	}
	iface := cfg.Interfaces[0]
	if iface.Number() != 0 {
		t.Errorf("interface number = %d, want 0", iface.Number())
	}
	if len(iface.AltSettings) != 2 {
		t.Fatalf("alt settings = %d, want 2", len(iface.AltSettings))
	}

	alt0 := iface.AltSettings[0]
	if alt0.AlternateSetting != 0 || alt0.InterfaceClass != 0x08 || len(alt0.Endpoints) != 2 {
		t.Errorf("alt0 = %+v, want alt 0 class 0x08 with 2 endpoints", alt0)
	}
	if alt0.Endpoints[0].EndpointAddress != 0x81 || alt0.Endpoints[0].MaxPacketSize != 512 || alt0.Endpoints[0].Interval != 0 {
		t.Errorf("alt0 ep0 = %+v, want addr 0x81 maxpkt 512 interval 0", alt0.Endpoints[0])
	}

	alt1 := iface.AltSettings[1]
	if alt1.AlternateSetting != 1 || alt1.InterfaceProtocol != 0x62 || len(alt1.Endpoints) != 4 {
		t.Fatalf("alt1 = %+v, want alt 1 protocol 0x62 with 4 endpoints", alt1)
	}
	wantAddr := []byte{0x01, 0x82, 0x83, 0x04}
	for i, ep := range alt1.Endpoints {
		if ep.EndpointAddress != wantAddr[i] {
			t.Errorf("alt1 ep%d addr = %#x, want %#x", i, ep.EndpointAddress, wantAddr[i])
		}
		wantExtra := []byte{0x04, 0x24, byte(i + 1), 0x00}
		if !slices.Equal(ep.Extra, wantExtra) {
			t.Errorf("alt1 ep%d Extra = % x, want % x", i, ep.Extra, wantExtra)
		}
		if ep.Companion != nil {
			t.Errorf("alt1 ep%d unexpected companion", i)
		}
	}
}

// syntheticBlob is a hand-built composite device covering the descriptor types
// absent from the UAS sample: a second configuration, an interface association
// descriptor, a config-level vendor extra, and a SuperSpeed endpoint companion.
var syntheticBlob = []byte{
	// device descriptor (2 configs)
	0x12, 0x01, 0x00, 0x03, 0xef, 0x02, 0x01, 0x09, 0xcd, 0xab, 0x34, 0x12, 0x00, 0x01, 0x01, 0x02, 0x03, 0x02,
	// --- configuration 1 (wTotalLength=0x2c=44) ---
	0x09, 0x02, 0x2c, 0x00, 0x01, 0x01, 0x00, 0x80, 0x32,
	// IAD (bLength 8, type 0x0b): first iface 0, count 2, function class 0xef
	0x08, 0x0b, 0x00, 0x02, 0xef, 0x02, 0x01, 0x00,
	// config-level vendor descriptor (type 0xff) -> cfg.Extra
	0x05, 0xff, 0xaa, 0xbb, 0xcc,
	// interface 0, alt 0 (1 endpoint)
	0x09, 0x04, 0x00, 0x00, 0x01, 0xff, 0x00, 0x00, 0x00,
	// SuperSpeed bulk endpoint 0x81, maxpkt 1024
	0x07, 0x05, 0x81, 0x02, 0x00, 0x04, 0x00,
	// SS endpoint companion: maxBurst 0x0f
	0x06, 0x30, 0x0f, 0x00, 0x00, 0x00,
	// --- configuration 2 (wTotalLength=0x12=18) ---
	0x09, 0x02, 0x12, 0x00, 0x01, 0x02, 0x00, 0x80, 0x32,
	// interface 0, alt 0 (HID, 0 endpoints)
	0x09, 0x04, 0x00, 0x00, 0x00, 0x03, 0x00, 0x00, 0x00,
}

func TestDecodeDescriptorSynthetic(t *testing.T) {
	des, err := DecodeDescriptor(bytes.NewReader(syntheticBlob))
	if err != nil {
		t.Fatal(err)
	}
	if des.Device.BCDUSB != 0x0300 || des.Device.VendorID != 0xabcd || des.Device.NumConfigurations != 2 {
		t.Errorf("device = %+v, want BCDUSB 0x0300 VID 0xabcd 2 configs", des.Device)
	}
	if len(des.Configurations) != 2 {
		t.Fatalf("configs = %d, want 2", len(des.Configurations))
	}

	cfg1 := des.Configurations[0]
	if cfg1.ConfigurationValue != 1 {
		t.Errorf("cfg1 value = %d, want 1", cfg1.ConfigurationValue)
	}
	if len(cfg1.InterfaceAssociations) != 1 {
		t.Fatalf("cfg1 IADs = %d, want 1", len(cfg1.InterfaceAssociations))
	}
	iad := cfg1.InterfaceAssociations[0]
	if iad.FirstInterface != 0 || iad.InterfaceCount != 2 || iad.FunctionClass != 0xef {
		t.Errorf("IAD = %+v, want first 0 count 2 class 0xef", iad)
	}
	if !slices.Equal(cfg1.Extra, []byte{0x05, 0xff, 0xaa, 0xbb, 0xcc}) {
		t.Errorf("cfg1.Extra = % x, want 05 ff aa bb cc", cfg1.Extra)
	}
	if len(cfg1.Interfaces) != 1 || len(cfg1.Interfaces[0].AltSettings) != 1 {
		t.Fatalf("cfg1 interfaces/alts = %d/%v", len(cfg1.Interfaces), cfg1.Interfaces)
	}
	ep := cfg1.Interfaces[0].AltSettings[0].Endpoints[0]
	if ep.MaxPacketSize != 1024 {
		t.Errorf("ep maxpkt = %d, want 1024", ep.MaxPacketSize)
	}
	if ep.Companion == nil || ep.Companion.MaxBurst != 0x0f {
		t.Errorf("ep companion = %+v, want MaxBurst 0x0f", ep.Companion)
	}

	cfg2 := des.Configurations[1]
	if cfg2.ConfigurationValue != 2 {
		t.Errorf("cfg2 value = %d, want 2", cfg2.ConfigurationValue)
	}
	if cfg2.Interfaces[0].AltSettings[0].InterfaceClass != 0x03 {
		t.Errorf("cfg2 iface class = %#x, want 0x03", cfg2.Interfaces[0].AltSettings[0].InterfaceClass)
	}
}

func TestDecodeDescriptorErrors(t *testing.T) {
	// A length byte of 1 is invalid: every descriptor has at least bLength and
	// bDescriptorType.
	if _, err := DecodeDescriptor(bytes.NewReader([]byte{0x01})); err == nil {
		t.Error("expected error for sub-minimum bLength")
	}
	// Truncated: claims 18 bytes but supplies far fewer.
	if _, err := DecodeDescriptor(bytes.NewReader([]byte{0x12, 0x01, 0x00})); err == nil {
		t.Error("expected error for truncated descriptor")
	}
}

// TestDecodeDescriptorLittleEndian pins the wire-format contract: descriptors are
// little-endian whatever the host CPU. The fields below use asymmetric byte pairs,
// so a regression to big- or native-endian flips a value and fails here on any
// GOARCH, big-endian ones included.
func TestDecodeDescriptorLittleEndian(t *testing.T) {
	blob := []byte{
		// bcdUSB=0x0201, idVendor=0x1234, idProduct=0xabcd, bcdDevice=0x0102,
		// each stored low byte first.
		0x12, 0x01 /* bcdUSB */, 0x01, 0x02, 0x00, 0x00, 0x00, 0x40,
		/* idVendor */ 0x34, 0x12 /* idProduct */, 0xcd, 0xab,
		/* bcdDevice */ 0x02, 0x01, 0x00, 0x00, 0x00, 0x01,
		// configuration: wTotalLength=0x0019 (25 = 9+9+7), one interface.
		0x09, 0x02, 0x19, 0x00, 0x01, 0x01, 0x00, 0x80, 0x32,
		// interface 0, alt 0, 1 endpoint.
		0x09, 0x04, 0x00, 0x00, 0x01, 0x08, 0x06, 0x50, 0x00,
		// endpoint 0x81, wMaxPacketSize=0x0240 (576), asymmetric bytes.
		0x07, 0x05, 0x81, 0x02, 0x40, 0x02, 0x00,
	}
	des, err := DecodeDescriptor(bytes.NewReader(blob))
	if err != nil {
		t.Fatal(err)
	}
	d := des.Device
	if d.BCDUSB != 0x0201 || d.VendorID != 0x1234 || d.ProductID != 0xabcd || d.BCDDevice != 0x0102 {
		t.Errorf("device LE decode = {BCDUSB %#04x VID %#04x PID %#04x BCDDevice %#04x}, want {0x0201 0x1234 0xabcd 0x0102}",
			d.BCDUSB, d.VendorID, d.ProductID, d.BCDDevice)
	}
	if got := des.Configurations[0].TotalLength; got != 0x0019 {
		t.Errorf("config TotalLength = %#04x, want 0x0019", got)
	}
	if got := des.Configurations[0].Interfaces[0].AltSettings[0].Endpoints[0].MaxPacketSize; got != 0x0240 {
		t.Errorf("endpoint MaxPacketSize = %#04x, want 0x0240", got)
	}
}

// TestDecodeDescriptorZeroPadding checks that a blob padded with zero bytes,
// as some devices pad up to wTotalLength, parses instead of failing.
func TestDecodeDescriptorZeroPadding(t *testing.T) {
	blob := []byte{
		18, 0x01, 0x00, 0x02, 0x00, 0x00, 0x00, 0x40,
		0x6b, 0x1d, 0x02, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		9, 0x02, 18, 0x00, 0x01, 0x01, 0x00, 0xa0, 0x31,
		9, 0x04, 0x00, 0x00, 0x00, 0xff, 0x00, 0x00, 0x00,
		0, 0, 0, 0,
	}
	d, err := DecodeDescriptor(bytes.NewReader(blob))
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Configurations) != 1 || len(d.Configurations[0].Interfaces) != 1 {
		t.Errorf("parsed %+v, want one configuration with one interface", d.Configurations)
	}
}

// TestDecodeDescriptorIADResetsContext checks that a class descriptor after an
// interface association descriptor belongs to the configuration, not to the
// previous function's last endpoint.
func TestDecodeDescriptorIADResetsContext(t *testing.T) {
	blob := []byte{
		18, 0x01, 0x00, 0x02, 0xef, 0x02, 0x01, 0x40,
		0x6b, 0x1d, 0x02, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		9, 0x02, 40, 0x00, 0x02, 0x01, 0x00, 0xa0, 0x31,
		9, 0x04, 0x00, 0x00, 0x01, 0xff, 0x00, 0x00, 0x00,
		7, 0x05, 0x81, 0x02, 0x40, 0x00, 0x00,
		8, 0x0b, 0x01, 0x01, 0x0e, 0x03, 0x00, 0x00, // IAD for interface 1
		4, 0x24, 0x01, 0x00, // class descriptor after the IAD
	}
	d, err := DecodeDescriptor(bytes.NewReader(blob))
	if err != nil {
		t.Fatal(err)
	}
	cfg := d.Configurations[0]
	ep := cfg.Interfaces[0].AltSettings[0].Endpoints[0]
	if len(ep.Extra) != 0 {
		t.Errorf("endpoint Extra = % x, want none", ep.Extra)
	}
	if !bytes.Equal(cfg.Extra, []byte{4, 0x24, 0x01, 0x00}) {
		t.Errorf("config Extra = % x, want the class descriptor", cfg.Extra)
	}
}
