package usb

import (
	"context"
	"encoding/binary"
	"slices"
	"testing"
	"unicode/utf16"
)

// stringDescBytes builds a USB string descriptor (bLength, type 0x03, UTF-16LE).
func stringDescBytes(s string) []byte {
	units := utf16.Encode([]rune(s))
	b := make([]byte, 2+2*len(units))
	b[0] = byte(len(b))
	b[1] = descTypeString
	for i, u := range units {
		binary.LittleEndian.PutUint16(b[2+i*2:], u)
	}
	return b
}

func TestStringDescriptor(t *testing.T) {
	want := "Hi"
	fake := &fakeDevice{controlFn: func(_, _ byte, _, _ uint16, data []byte) (int, error) {
		return copy(data, stringDescBytes(want)), nil
	}}
	h := newTestHandle(fake, false)
	got, err := h.StringDescriptor(context.Background(), 2, 0x0409)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("StringDescriptor = %q, want %q", got, want)
	}
}

func TestStringDescriptorASCII(t *testing.T) {
	want := "Wögen" // exercises non-ASCII UTF-16 decoding
	fake := &fakeDevice{controlFn: func(_, _ byte, value, _ uint16, data []byte) (int, error) {
		switch value {
		case uint16(descTypeString) << 8: // language ID table (index 0)
			return copy(data, []byte{4, descTypeString, 0x09, 0x04}), nil
		case uint16(descTypeString)<<8 | 3: // string index 3
			return copy(data, stringDescBytes(want)), nil
		}
		return 0, nil
	}}
	h := newTestHandle(fake, false)
	got, err := h.StringDescriptorASCII(context.Background(), 3)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("StringDescriptorASCII = %q, want %q", got, want)
	}
}

func TestStringDescriptorASCIIIndexZero(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	got, err := h.StringDescriptorASCII(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Errorf("= %q, want empty", got)
	}
	if containsOp(fake.ops, "control") {
		t.Error("index 0 should not issue a control transfer")
	}
}

func TestManufacturerString(t *testing.T) {
	want := "Acme"
	fake := &fakeDevice{controlFn: func(_, _ byte, value, _ uint16, data []byte) (int, error) {
		if value == uint16(descTypeString)<<8 { // language ID table
			return copy(data, []byte{4, descTypeString, 0x09, 0x04}), nil
		}
		return copy(data, stringDescBytes(want)), nil
	}}
	dev := &Device{Descriptor: &Descriptor{Device: &DeviceDescriptor{ManufacturerIndex: 1}}}
	h := &DeviceHandle{dev: dev, desc: fake, claimed: map[int]struct{}{}, detached: map[int]struct{}{}}
	got, err := h.ManufacturerString(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("ManufacturerString = %q, want %q", got, want)
	}
}

func TestDecodeStringDescriptorErrors(t *testing.T) {
	if _, err := decodeStringDescriptor([]byte{1}); err == nil {
		t.Error("want error for short descriptor")
	}
	if _, err := decodeStringDescriptor([]byte{4, descTypeConfig, 0, 0}); err == nil {
		t.Error("want error for wrong descriptor type")
	}
	// A bLength byte below 2 must be an error, not a slice bounds panic.
	for _, b := range [][]byte{
		{0x00, descTypeString},
		{0x01, descTypeString},
		{0x01, descTypeString, 0x41},
	} {
		if _, err := decodeStringDescriptor(b); err == nil {
			t.Errorf("decodeStringDescriptor(% x): want error, got nil", b)
		}
	}
}

func TestBOSDescriptor(t *testing.T) {
	// A 5-byte BOS header plus one 7-byte device capability.
	full := []byte{
		0x05, descTypeBOS, 0x0c, 0x00, 0x01,
		0x07, descTypeDeviceCapability, 0x02, 0x06, 0x00, 0x00, 0x00,
	}
	fake := &fakeDevice{controlFn: func(_, _ byte, _, _ uint16, data []byte) (int, error) {
		return copy(data, full), nil
	}}
	h := newTestHandle(fake, false)
	bos, err := h.BOSDescriptor(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(bos.DeviceCapabilities) != 1 {
		t.Fatalf("capabilities = %d, want 1", len(bos.DeviceCapabilities))
	}
	c := bos.DeviceCapabilities[0]
	if c.Type != 0x02 {
		t.Errorf("capability type = %#x, want 0x02", c.Type)
	}
	if !slices.Equal(c.Data, []byte{0x06, 0x00, 0x00, 0x00}) {
		t.Errorf("capability data = % x, want 06 00 00 00", c.Data)
	}
	if c.USB2Ext == nil {
		t.Fatal("USB2Ext = nil, want decoded USB 2.0 Extension")
	}
	if c.USB2Ext.Attributes != 0x06 {
		t.Errorf("USB2Ext.Attributes = %#x, want 0x06", c.USB2Ext.Attributes)
	}
	if !c.USB2Ext.LPMSupported {
		t.Error("USB2Ext.LPMSupported = false, want true (bmAttributes bit 1 set)")
	}
}

// capRecord builds a BOS device-capability descriptor record.
func capRecord(capType byte, payload []byte) []byte {
	rec := make([]byte, 3+len(payload))
	rec[0] = byte(len(rec))
	rec[1] = descTypeDeviceCapability
	rec[2] = capType
	copy(rec[3:], payload)
	return rec
}

// bosBlob builds a full BOS descriptor: the header, with wTotalLength and
// bNumDeviceCaps filled in, followed by the capability records.
func bosBlob(caps ...[]byte) []byte {
	total := 5
	for _, c := range caps {
		total += len(c)
	}
	blob := make([]byte, 5, total)
	blob[0] = 0x05
	blob[1] = descTypeBOS
	binary.LittleEndian.PutUint16(blob[2:], uint16(total))
	blob[4] = byte(len(caps))
	for _, c := range caps {
		blob = append(blob, c...)
	}
	return blob
}

func TestBOSDescriptorDecode(t *testing.T) {
	ssp := []byte{
		0x00,                   // bReserved
		0x01, 0x00, 0x00, 0x00, // bmAttributes: count-1 = 1 -> 2 sublink attrs
		0x34, 0x12, // wFunctionalitySupport
		0x00, 0x00, // wReserved
		0x64, 0x40, 0x0a, 0x00, // attr0 raw = 0x000a4064
		0xb5, 0x00, 0x14, 0x00, // attr1 raw = 0x001400b5
	}
	full := bosBlob(
		capRecord(0x02, []byte{0x02, 0x01, 0x00, 0x00}),                                                                               // USB 2.0 Extension, LPM set
		capRecord(0x03, []byte{0x02, 0x0e, 0x00, 0x01, 0x0a, 0xff, 0x07}),                                                             // SuperSpeed
		capRecord(0x04, []byte{0x00, 0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18, 0x19, 0x1a, 0x1b, 0x1c, 0x1d, 0x1e, 0x1f}), // Container ID
		capRecord(0x0a, ssp),                // SuperSpeedPlus
		capRecord(0x05, []byte{0xaa, 0xbb}), // Platform (unrecognized -> raw only)
	)
	fake := &fakeDevice{controlFn: func(_, _ byte, _, _ uint16, data []byte) (int, error) {
		return copy(data, full), nil
	}}
	h := newTestHandle(fake, false)
	bos, err := h.BOSDescriptor(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(bos.DeviceCapabilities) != 5 {
		t.Fatalf("capabilities = %d, want 5", len(bos.DeviceCapabilities))
	}

	ext := bos.DeviceCapabilities[0].USB2Ext
	if ext == nil || ext.Attributes != 0x00000102 || !ext.LPMSupported {
		t.Errorf("USB2Ext = %+v, want Attributes=0x102 LPM=true", ext)
	}

	ss := bos.DeviceCapabilities[1].SuperSpeed
	if ss == nil {
		t.Fatal("SuperSpeed = nil")
	}
	if ss.Attributes != 0x02 || ss.SpeedsSupported != 0x000e || ss.FunctionalitySupport != 0x01 ||
		ss.U1ExitLatency != 0x0a || ss.U2ExitLatency != 0x07ff {
		t.Errorf("SuperSpeed = %+v", ss)
	}

	cid := bos.DeviceCapabilities[2].ContainerID
	if cid == nil {
		t.Fatal("ContainerID = nil")
	}
	wantUUID := [16]byte{0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18, 0x19, 0x1a, 0x1b, 0x1c, 0x1d, 0x1e, 0x1f}
	if cid.ContainerID != wantUUID {
		t.Errorf("ContainerID = % x, want % x", cid.ContainerID, wantUUID)
	}

	sspc := bos.DeviceCapabilities[3].SuperSpeedPlus
	if sspc == nil {
		t.Fatal("SuperSpeedPlus = nil")
	}
	if sspc.Attributes != 0x00000001 || sspc.FunctionalitySupport != 0x1234 {
		t.Errorf("SuperSpeedPlus header = %+v", sspc)
	}
	if len(sspc.SublinkAttributes) != 2 {
		t.Fatalf("SublinkAttributes = %d, want 2", len(sspc.SublinkAttributes))
	}
	a0 := sspc.SublinkAttributes[0]
	if a0.SSID != 4 || a0.LaneSpeedExponent != 2 || a0.SublinkType != 1 || a0.LinkProtocol != 1 || a0.LaneSpeedMantissa != 10 {
		t.Errorf("sublink attr0 = %+v", a0)
	}
	a1 := sspc.SublinkAttributes[1]
	if a1.SSID != 5 || a1.LaneSpeedExponent != 3 || a1.SublinkType != 2 || a1.LinkProtocol != 0 || a1.LaneSpeedMantissa != 20 {
		t.Errorf("sublink attr1 = %+v", a1)
	}

	plat := bos.DeviceCapabilities[4]
	if plat.USB2Ext != nil || plat.SuperSpeed != nil || plat.ContainerID != nil || plat.SuperSpeedPlus != nil {
		t.Error("unrecognized capability got a non-nil typed field")
	}
	if !slices.Equal(plat.Data, []byte{0xaa, 0xbb}) {
		t.Errorf("unrecognized capability data = % x, want aa bb", plat.Data)
	}
}

// A capability whose payload is too short for its type must leave the typed field
// nil while still preserving the raw Data.
func TestBOSDescriptorTruncatedPayload(t *testing.T) {
	full := bosBlob(capRecord(0x03, []byte{0x02, 0x0e, 0x00})) // SuperSpeed needs 7 payload bytes
	fake := &fakeDevice{controlFn: func(_, _ byte, _, _ uint16, data []byte) (int, error) {
		return copy(data, full), nil
	}}
	h := newTestHandle(fake, false)
	bos, err := h.BOSDescriptor(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(bos.DeviceCapabilities) != 1 {
		t.Fatalf("capabilities = %d, want 1", len(bos.DeviceCapabilities))
	}
	c := bos.DeviceCapabilities[0]
	if c.SuperSpeed != nil {
		t.Errorf("SuperSpeed = %+v, want nil for truncated payload", c.SuperSpeed)
	}
	if !slices.Equal(c.Data, []byte{0x02, 0x0e, 0x00}) {
		t.Errorf("capability data = % x, want 02 0e 00", c.Data)
	}
}

// A device returning a short header must produce an error rather than parsing
// zeroed-out fields.
func TestBOSDescriptorShortHeader(t *testing.T) {
	fake := &fakeDevice{controlFn: func(_, _ byte, _, _ uint16, data []byte) (int, error) {
		return min(3, len(data)), nil
	}}
	h := newTestHandle(fake, false)
	if _, err := h.BOSDescriptor(context.Background()); err == nil {
		t.Fatal("BOSDescriptor returned nil error on a short header read")
	}
}

// TestStringDescriptorLength checks that string descriptors are requested with
// wLength 255, the largest bLength can express; some devices stall on 256.
func TestStringDescriptorLength(t *testing.T) {
	var lengths []int
	fake := &fakeDevice{controlFn: func(_, _ byte, _, _ uint16, data []byte) (int, error) {
		lengths = append(lengths, len(data))
		return copy(data, []byte{0x04, 0x03, 0x09, 0x04}), nil
	}}
	h := newTestHandle(fake, false)
	if _, err := h.StringDescriptorASCII(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if len(lengths) != 2 || lengths[0] != 255 || lengths[1] != 255 {
		t.Errorf("request lengths = %v, want [255 255]", lengths)
	}
}

// TestBOSDescriptorShortRead checks that the BOS is parsed only from the bytes
// the device returned, not from the rest of the wTotalLength buffer.
func TestBOSDescriptorShortRead(t *testing.T) {
	blob := bosBlob(capRecord(0x02, []byte{0x06, 0, 0, 0}), capRecord(0x04, make([]byte, 17)))
	short := len(blob) - 20 // the second, 20-byte capability did not arrive
	fake := &fakeDevice{controlFn: func(_, _ byte, _, _ uint16, data []byte) (int, error) {
		copy(data, blob) // leaves stale bytes past what the device "returned"
		if len(data) < len(blob) {
			return len(data), nil // the 5-byte header read
		}
		return short, nil
	}}
	h := newTestHandle(fake, false)
	bos, err := h.BOSDescriptor(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(bos.DeviceCapabilities) != 1 {
		t.Errorf("capabilities = %d, want 1 (only the bytes returned)", len(bos.DeviceCapabilities))
	}
}
