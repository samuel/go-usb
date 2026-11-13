package usbids

import (
	"strings"
	"testing"
)

// sampleIDs mirrors the real usb.ids layout: a blank/comment preamble, vendors
// at column zero with tab-indented products, then a class section whose
// indented sub-entries must not be read as products.
const sampleIDs = `# comment line
0922  Dymo-CoStar Corp.
	0020  LabelWriter 450
1d6b  Linux Foundation
	0002  2.0 root hub
	0003  3.0 root hub
ffff  Lonely Vendor
C 03  Human Interface Device
	01  Boot Interface Subclass
		01  Keyboard
		02  Mouse
C 09  Hub
	00  Full speed (or root) hub
`

func TestParseIDs(t *testing.T) {
	ids, err := ParseIDs(strings.NewReader(sampleIDs))
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		got  string
		want string
	}{
		{"vendor", ids.Vendor(0x0922), "Dymo-CoStar Corp."},
		{"product", ids.Product(0x0922, 0x0020), "LabelWriter 450"},
		{"name both", ids.Name(0x0922, 0x0020), "Dymo-CoStar Corp. LabelWriter 450"},
		{"name root hub", ids.Name(0x1d6b, 0x0002), "Linux Foundation 2.0 root hub"},
		{"name vendor only", ids.Name(0xffff, 0x1234), "Lonely Vendor"},
		{"name unknown", ids.Name(0x0001, 0x0001), ""},
	}
	for _, tt := range tests {
		if tt.got != tt.want {
			t.Errorf("%s = %q, want %q", tt.name, tt.got, tt.want)
		}
	}

	// The "00  Full speed…" line is a sub-entry of the `C 09` class section, not
	// a product of vendor 1d6b, and must not have been recorded.
	if got := ids.Product(0x1d6b, 0x0000); got != "" {
		t.Errorf("class sub-entry leaked as product: %q", got)
	}

	if got := ids.Class(0x09); got != "Hub" {
		t.Errorf("Class(0x09) = %q, want Hub", got)
	}
	if got := ids.Class(0x42); got != "" {
		t.Errorf("Class(0x42) = %q, want empty", got)
	}
}

func TestClassName(t *testing.T) {
	ids, err := ParseIDs(strings.NewReader(sampleIDs))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name                      string
		class, subclass, protocol byte
		want                      string
	}{
		{"protocol exact", 0x03, 0x01, 0x01, "Keyboard"},
		{"protocol exact mouse", 0x03, 0x01, 0x02, "Mouse"},
		{"subclass fallback", 0x03, 0x01, 0x99, "Boot Interface Subclass"},
		{"class fallback", 0x03, 0x99, 0x99, "Human Interface Device"},
		{"unknown class", 0x42, 0x00, 0x00, ""},
	}
	for _, tt := range tests {
		if got := ids.ClassName(tt.class, tt.subclass, tt.protocol); got != tt.want {
			t.Errorf("%s: ClassName(%02x,%02x,%02x) = %q, want %q",
				tt.name, tt.class, tt.subclass, tt.protocol, got, tt.want)
		}
	}

	// The double-tab protocol lines must not have leaked as subclasses or products.
	if got := ids.subclasses[subclassKey(0x03, 0x99)]; got != "" {
		t.Errorf("unexpected subclass leak: %q", got)
	}
}

func TestParseIDsEmpty(t *testing.T) {
	ids, err := ParseIDs(strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if got := ids.Name(0x0922, 0x0020); got != "" {
		t.Errorf("Name on empty db = %q, want \"\"", got)
	}
}

func TestNilIDs(t *testing.T) {
	var db *IDs
	if got := db.Vendor(0x0922); got != "" {
		t.Errorf("nil Vendor = %q, want \"\"", got)
	}
	if got := db.Product(0x0922, 0x0020); got != "" {
		t.Errorf("nil Product = %q, want \"\"", got)
	}
	if got := db.Name(0x0922, 0x0020); got != "" {
		t.Errorf("nil Name = %q, want \"\"", got)
	}
	if got := db.Class(0x09); got != "" {
		t.Errorf("nil Class = %q, want \"\"", got)
	}
	if got := db.ClassName(0x03, 0x01, 0x01); got != "" {
		t.Errorf("nil ClassName = %q, want \"\"", got)
	}
}

// TestParseIDsCRLF checks that a usb.ids file with CRLF line endings parses
// with no carriage return left in the names. bufio.ScanLines strips the \r;
// this pins that the parser keeps relying on it.
func TestParseIDsCRLF(t *testing.T) {
	ids, err := ParseIDs(strings.NewReader(strings.ReplaceAll(sampleIDs, "\n", "\r\n")))
	if err != nil {
		t.Fatal(err)
	}
	if got := ids.Vendor(0x1d6b); got != "Linux Foundation" {
		t.Errorf("Vendor = %q, want Linux Foundation", got)
	}
	if got := ids.Product(0x1d6b, 0x0002); got != "2.0 root hub" {
		t.Errorf("Product = %q, want 2.0 root hub", got)
	}
	if got := ids.ClassName(0x03, 0x01, 0x02); got != "Mouse" {
		t.Errorf("ClassName = %q, want Mouse", got)
	}
}
