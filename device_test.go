package usb

import "testing"

// names is a NameSource backed by maps. A nil *names finds nothing.
type names struct {
	vendors  map[uint16]string
	products map[uint32]string // vid<<16|pid
}

func (n *names) Vendor(vid uint16) string {
	if n == nil {
		return ""
	}
	return n.vendors[vid]
}

func (n *names) Product(vid, pid uint16) string {
	if n == nil {
		return ""
	}
	return n.products[uint32(vid)<<16|uint32(pid)]
}

func TestDeviceName(t *testing.T) {
	primary := &names{
		vendors:  map[uint16]string{0x1d6b: "Linux Foundation", 0x046d: "Logitech, Inc."},
		products: map[uint32]string{0x1d6b0002: "2.0 root hub"},
	}
	fallback := &names{
		vendors:  map[uint16]string{0x1d6b: "shadowed", 0x05ac: "Apple, Inc."},
		products: map[uint32]string{0x1d6b0002: "shadowed", 0x05ac1234: "Keyboard", 0x046dc999: "Mouse"},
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
			"Apple, Inc. Keyboard",
		},
		{
			// Vendor and product resolve independently: the vendor from the first
			// source, the product from the second.
			"vendor and product from different sources",
			&Device{VendorID: 0x046d, ProductID: 0xc999},
			"Logitech, Inc. Mouse",
		},
		{
			// A known vendor no longer hides the device's own product string.
			"known vendor, product from descriptor",
			&Device{VendorID: 0x046d, ProductID: 0x0001, Manufacturer: "Logi", Product: "Widget"},
			"Logitech, Inc. Widget",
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
	var nilNames *names
	if got := d.Name(nil, nilNames); got != "Acme Widget" {
		t.Errorf("Name(nil, nilNames) = %q, want %q", got, "Acme Widget")
	}
	if got := d.Name(); got != "Acme Widget" {
		t.Errorf("Name() = %q, want %q", got, "Acme Widget")
	}
}
