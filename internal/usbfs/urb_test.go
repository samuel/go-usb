//go:build linux

package usbfs

import (
	"testing"
	"unsafe"
)

// TestURBSize guards the URB layout against the kernel's struct usbdevfs_urb: 56
// bytes on 64-bit, 44 on 32-bit, the size the SUBMITURB request number encodes.
func TestURBSize(t *testing.T) {
	want := 56
	if unsafe.Sizeof(uintptr(0)) == 4 {
		want = 44
	}
	if got := int(unsafe.Sizeof(URB{})); got != want {
		t.Errorf("unsafe.Sizeof(URB{}) = %d, want %d", got, want)
	}
	// The iso descriptors follow the URB header, so its size must be 4-byte
	// aligned for them.
	if got := int(unsafe.Sizeof(URB{})) % 4; got != 0 {
		t.Errorf("Sizeof(URB) not 4-aligned (remainder %d)", got)
	}
}

func TestISOPacketDescLayout(t *testing.T) {
	if got := unsafe.Sizeof(ISOPacketDesc{}); got != 12 {
		t.Errorf("unsafe.Sizeof(ISOPacketDesc{}) = %d, want 12", got)
	}
	if got := unsafe.Alignof(ISOPacketDesc{}); got != 4 {
		t.Errorf("unsafe.Alignof(ISOPacketDesc{}) = %d, want 4", got)
	}
}

func TestNewISOURBAlignment(t *testing.T) {
	urb, descs, backing := NewISOURB(3)
	if len(descs) != 3 {
		t.Fatalf("descs len = %d, want 3", len(descs))
	}
	if len(backing) == 0 {
		t.Fatal("backing not allocated")
	}
	// The URB base must be 8-byte aligned, since it has uintptr fields.
	if got := uintptr(unsafe.Pointer(urb)) % 8; got != 0 {
		t.Errorf("URB base not 8-aligned (remainder %d)", got)
	}
	// The descs must sit immediately after the URB header in the same block.
	wantDescAddr := uintptr(unsafe.Pointer(urb)) + unsafe.Sizeof(URB{})
	if got := uintptr(unsafe.Pointer(&descs[0])); got != wantDescAddr {
		t.Errorf("descs base = %#x, want %#x (URB base + Sizeof(URB))", got, wantDescAddr)
	}
}
