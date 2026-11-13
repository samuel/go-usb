package usb

import "testing"

// nameMap is a NameSource keyed by vid<<16|pid. A nil map finds nothing.
type nameMap map[uint32]string

func (m nameMap) Name(vid, pid uint16) string {
	return m[uint32(vid)<<16|uint32(pid)]
}

func TestDeviceName(t *testing.T) {
	primary := nameMap{0x1d6b0002: "Linux Foundation 2.0 root hub"}
	fallback := nameMap{
		0x1d6b0002: "shadowed",
		0x05ac1234: "Generic 05xx",
	}

	cases := []struct {
		name string
		dev  *Device
		want string
	}{
		{
			// The first source wins over later sources and descriptor strings.
			"first source hit",
			&Device{VendorID: 0x1d6b, ProductID: 0x0002, Manufacturer: "X", Product: "Y"},
			"Linux Foundation 2.0 root hub",
		},
		{
			"later source fallback",
			&Device{VendorID: 0x05ac, ProductID: 0x1234, Manufacturer: "X", Product: "Y"},
			"Generic 05xx",
		},
		{
			// Every source misses; descriptor strings are the last resort.
			"descriptor strings",
			&Device{VendorID: 0x9999, ProductID: 0x9999, Manufacturer: "Acme", Product: "Widget"},
			"Acme Widget",
		},
		{
			"nothing known",
			&Device{VendorID: 0x9999, ProductID: 0x9999},
			"",
		},
	}
	for _, tc := range cases {
		if got := tc.dev.Name(primary, fallback); got != tc.want {
			t.Errorf("%s: Name = %q, want %q", tc.name, got, tc.want)
		}
	}

	// Nil sources (untyped or typed) must not panic and fall through to strings.
	d := &Device{VendorID: 0x1d6b, ProductID: 0x0002, Manufacturer: "Acme", Product: "Widget"}
	var nilMap nameMap
	if got := d.Name(nil, nilMap); got != "Acme Widget" {
		t.Errorf("Name(nil, nilMap) = %q, want %q", got, "Acme Widget")
	}
	if got := d.Name(); got != "Acme Widget" {
		t.Errorf("Name() = %q, want %q", got, "Acme Widget")
	}
}
