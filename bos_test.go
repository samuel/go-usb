package usb

import (
	"encoding/binary"
	"testing"
)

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

func TestParseBOS(t *testing.T) {
	blob := bosBlob(
		capRecord(capTypeUSB2Ext, []byte{0x06, 0, 0, 0}),
		capRecord(capTypeContainerID, append([]byte{0}, make([]byte, 16)...)),
		capRecord(0x7f, []byte{1, 2, 3}),
	)
	bos, err := parseBOS(blob)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(bos.DeviceCapabilities); n != 3 {
		t.Fatalf("capabilities = %d, want 3", n)
	}
	if c := bos.DeviceCapabilities[0]; c.USB2Ext == nil || !c.USB2Ext.LPMSupported {
		t.Errorf("USB 2.0 extension = %+v", c.USB2Ext)
	}
	if c := bos.DeviceCapabilities[1]; c.ContainerID == nil {
		t.Error("container ID not decoded")
	}
	if c := bos.DeviceCapabilities[2]; c.Type != 0x7f || string(c.Data) != "\x01\x02\x03" {
		t.Errorf("unknown capability = %+v", c)
	}

	// A truncated record ends the parse, keeping the records before it.
	bos, err = parseBOS(blob[:len(blob)-2])
	if err != nil || len(bos.DeviceCapabilities) != 2 {
		t.Errorf("truncated: %d capabilities, %v", len(bos.DeviceCapabilities), err)
	}
	// A record shorter than its header ends the parse too.
	bad := bosBlob(capRecord(capTypeUSB2Ext, []byte{0x06, 0, 0, 0}))
	bad = append(bad, 0x02, descTypeDeviceCapability)
	if bos, err := parseBOS(bad); err != nil || len(bos.DeviceCapabilities) != 1 {
		t.Errorf("short record: %+v, %v", bos, err)
	}

	for name, b := range map[string][]byte{
		"empty":      nil,
		"short":      {0x05, descTypeBOS, 5},
		"wrong type": {0x05, 0x02, 5, 0, 0},
	} {
		if _, err := parseBOS(b); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}
