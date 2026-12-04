package iokit

import "testing"

// TestControlRejectsLongData checks that a data stage longer than the 16-bit
// wLength can express is rejected before any IOKit call.
func TestControlRejectsLongData(t *testing.T) {
	var d Device // never opened; the length check must come first
	if _, err := d.Control(0x80, 0x06, 0, 0, make([]byte, 0x10000)); err == nil {
		t.Error("a 65536-byte control transfer was accepted")
	}
}
