package iokit

import (
	"strings"
	"testing"
)

// TestCFStringToGo round-trips strings through CFString, including ones longer
// than 1024 bytes, which used to come back empty, and non-ASCII ones that skip
// the CFStringGetCStringPtr fast path.
func TestCFStringToGo(t *testing.T) {
	if err := load(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"",
		"Apple Internal Keyboard",
		strings.Repeat("x", 5000),
		strings.Repeat("é€😀", 600), // multi-byte UTF-8, well over 1024 bytes
	} {
		s := cfStringCreateWithCString(0, want, kCFStringEncodingUTF8)
		if s == 0 {
			t.Fatalf("CFStringCreateWithCString failed for a %d-byte string", len(want))
		}
		got := cfStringToGo(s)
		cfRelease(s)
		if got != want {
			t.Errorf("round trip of a %d-byte string returned %d bytes", len(want), len(got))
		}
	}
	if got := cfStringToGo(0); got != "" {
		t.Errorf("null CFString = %q, want \"\"", got)
	}
}

// TestControlRejectsLongData checks that a data stage longer than the 16-bit
// wLength can express is rejected before any IOKit call.
func TestControlRejectsLongData(t *testing.T) {
	var d Device // never opened; the length check must come first
	if _, err := d.Control(0x80, 0x06, 0, 0, make([]byte, 0x10000)); err == nil {
		t.Error("a 65536-byte control transfer was accepted")
	}
}
