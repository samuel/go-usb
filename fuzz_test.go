package usb

import (
	"bytes"
	"encoding/binary"
	"reflect"
	"testing"
	"unicode/utf16"
	"unicode/utf8"
)

func FuzzDecodeDescriptor(f *testing.F) {
	f.Add(uasBlob)
	f.Add(syntheticBlob)
	f.Add(append(bytes.Clone(uasBlob), 0, 0, 0)) // padded
	f.Add(uasBlob[:len(uasBlob)-3])              // truncated
	f.Fuzz(func(t *testing.T, b []byte) {
		d, err := DecodeDescriptor(bytes.NewReader(b))
		if err != nil {
			if d != nil {
				t.Error("a descriptor and an error")
			}
			return
		}
		// size is the length of the records the tree accounts for.
		var size int
		checkExtra := func(extra []byte) {
			size += len(extra)
			for len(extra) > 0 {
				n := int(extra[0])
				if n < 2 || n > len(extra) {
					t.Fatalf("Extra is not whole records: % x", extra)
				}
				extra = extra[n:]
			}
		}
		if d.Device != nil {
			size += 18
		}
		for _, cfg := range d.Configurations {
			size += 9 + 8*len(cfg.InterfaceAssociations)
			checkExtra(cfg.Extra)
			seen := map[byte]bool{}
			for _, ci := range cfg.Interfaces {
				if len(ci.AltSettings) == 0 || seen[ci.Number()] {
					t.Fatalf("interface %d is empty or repeated", ci.Number())
				}
				seen[ci.Number()] = true
				for _, alt := range ci.AltSettings {
					if alt.InterfaceNumber != ci.Number() {
						t.Fatalf("interface %d grouped under %d", alt.InterfaceNumber, ci.Number())
					}
					size += 9
					checkExtra(alt.Extra)
					for _, ep := range alt.Endpoints {
						size += 7
						if ep.Companion != nil {
							size += 6
						}
						checkExtra(ep.Extra)
					}
				}
			}
		}
		if size > len(b) {
			t.Errorf("tree holds %d bytes of descriptors, input has %d", size, len(b))
		}
	})
}

func FuzzDecodeStringDescriptor(f *testing.F) {
	f.Add([]byte{2, descTypeString})
	f.Add([]byte{8, descTypeString, 'U', 0, 'S', 0, 'B', 0})
	f.Add([]byte{6, descTypeString, 0x3d, 0xd8, 0x0c, 0xdd}) // surrogate pair
	f.Add([]byte{4, descTypeString, 0x3d, 0xd8})             // lone surrogate
	f.Add([]byte{255, descTypeString, 'a', 0, 'b'})          // shorter than bLength
	f.Fuzz(func(t *testing.T, b []byte) {
		s, err := decodeStringDescriptor(b)
		if err != nil {
			return
		}
		if !utf8.ValidString(s) {
			t.Fatalf("invalid UTF-8: %q", s)
		}
		// A lone surrogate decodes to U+FFFD, also one unit.
		units := utf16.Encode([]rune(s))
		if want := (min(int(b[0]), len(b)) - 2) / 2; len(units) != want {
			t.Fatalf("%d UTF-16 units, want %d", len(units), want)
		}
		for i, u := range units {
			if in := binary.LittleEndian.Uint16(b[2+2*i:]); u != in && (u != utf8.RuneError || !utf16.IsSurrogate(rune(in))) {
				t.Errorf("unit %d = %#x, want %#x", i, u, in)
			}
		}
	})
}

func FuzzParseBOS(f *testing.F) {
	f.Add(bosBlob())
	f.Add(bosBlob(
		capRecord(capTypeUSB2Ext, []byte{0x06, 0, 0, 0}),
		capRecord(capTypeSuperSpeed, []byte{0, 0x0e, 0, 1, 10, 0xff, 0x07}),
		capRecord(capTypeContainerID, make([]byte, 17)),
		capRecord(capTypeSuperSpeedPlus, []byte{0, 1, 0, 0, 0, 1, 0x11, 0, 0, 0x30, 0x40, 0x0a, 0, 0xb0, 0x40, 0x0a, 0}),
		capRecord(0x7f, []byte{1, 2, 3}),
	))
	f.Add(append(bosBlob(), 2, descTypeDeviceCapability)) // malformed record
	f.Fuzz(func(t *testing.T, b []byte) {
		bos, err := parseBOS(b)
		if err != nil {
			return
		}
		recs := make([][]byte, len(bos.DeviceCapabilities))
		for i, c := range bos.DeviceCapabilities {
			recs[i] = capRecord(c.Type, c.Data)
		}
		again, err := parseBOS(bosBlob(recs...))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(again, bos) {
			t.Errorf("reparsed as %+v, want %+v", again, bos)
		}
	})
}
