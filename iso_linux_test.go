package usb

import (
	"slices"
	"testing"

	"golang.org/x/sys/unix"
	"samuelks.com/usb/internal/usbfs"
)

// errnoStatus returns the bit pattern the kernel stores in a packet status field
// for a negative errno. Going through a variable avoids a constant overflow.
func errnoStatus(e unix.Errno) uint32 {
	return uint32(-int32(e))
}

func TestSubmitIsoCompleted(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)

	buf := make([]byte, 100)
	tr, err := h.SubmitIso(0x81, DirectionIn, buf, []int{10, 20, 30})
	if err != nil {
		t.Fatal(err)
	}
	if tr.urb.Type != 0 { // URBTypeISO
		t.Errorf("urb.Type = %d, want 0 (iso)", tr.urb.Type)
	}
	if tr.urb.NumberOfPackets != 3 {
		t.Errorf("urb.NumberOfPackets = %d, want 3", tr.urb.NumberOfPackets)
	}
	if tr.urb.BufferLength != 60 {
		t.Errorf("urb.BufferLength = %d, want 60 (sum of packet lengths)", tr.urb.BufferLength)
	}
	// The requested per-packet lengths are written into the iso descriptors.
	wantLen := []uint32{10, 20, 30}
	for i, w := range wantLen {
		if tr.descs[i].Length != w {
			t.Errorf("descs[%d].Length = %d, want %d", i, tr.descs[i].Length, w)
		}
	}

	// Simulate what the poller does: the kernel fills in the per-packet lengths
	// and statuses, then the URB completes.
	tr.descs[0].ActualLength, tr.descs[0].Status = 10, 0
	tr.descs[1].ActualLength, tr.descs[1].Status = 15, 0
	tr.descs[2].ActualLength, tr.descs[2].Status = 0, errnoStatus(unix.EPIPE) // stall on packet 3
	fake.complete(tr.urb, 0, 0)
	<-tr.Done()

	pkts := tr.Packets()
	if len(pkts) != 3 {
		t.Fatalf("got %d packets, want 3", len(pkts))
	}
	if pkts[0].ActualLength != 10 || pkts[0].Status != TransferCompleted {
		t.Errorf("packet 0 = %+v", pkts[0])
	}
	if pkts[1].ActualLength != 15 || pkts[1].Status != TransferCompleted {
		t.Errorf("packet 1 = %+v", pkts[1])
	}
	if pkts[2].Status != TransferStall {
		t.Errorf("packet 2 status = %v, want stall", pkts[2].Status)
	}
	if tr.Status() != TransferCompleted {
		t.Errorf("overall status = %v, want completed", tr.Status())
	}
}

func TestIsoPacketBuffer(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	buf := make([]byte, 64)
	tr, err := h.SubmitIso(0x81, DirectionIn, buf, []int{10, 20, 30})
	if err != nil {
		t.Fatal(err)
	}
	// Packet sub-slices are laid out back to back by requested length.
	if got := len(tr.PacketBuffer(0)); got != 10 {
		t.Errorf("PacketBuffer(0) len = %d, want 10", got)
	}
	if got := len(tr.PacketBuffer(2)); got != 30 {
		t.Errorf("PacketBuffer(2) len = %d, want 30", got)
	}
	// PacketBuffer(2) should start at offset 10+20=30.
	p2 := tr.PacketBuffer(2)
	if &p2[0] != &buf[30] {
		t.Error("PacketBuffer(2) not at offset 30 in the data buffer")
	}
}

func TestSubmitIsoErrors(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	if _, err := h.SubmitIso(0x81, DirectionIn, make([]byte, 8), nil); err == nil {
		t.Error("expected error for zero packets")
	}
	if _, err := h.SubmitIso(0x81, DirectionIn, make([]byte, 8), []int{4, 8}); err == nil {
		t.Error("expected error when packet lengths exceed buffer")
	}
}

func TestIsoTransferShareCompleterPath(t *testing.T) {
	// A bulk and an iso transfer coexist in one handle's completer map, each
	// completing through its own complete method.
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	bulk, err := h.SubmitBulk(0x81, DirectionIn, make([]byte, 8))
	if err != nil {
		t.Fatal(err)
	}
	iso, err := h.SubmitIso(0x82, DirectionIn, make([]byte, 8), []int{8})
	if err != nil {
		t.Fatal(err)
	}
	iso.descs[0].ActualLength = 8
	fake.complete(iso.urb, 0, 0)
	fake.complete(bulk.urb, 0, 8)
	<-iso.Done()
	<-bulk.Done()
	if n, _ := bulk.Result(); n != 8 {
		t.Errorf("bulk Result n = %d, want 8", n)
	}
	if !slices.Equal([]int{iso.Packets()[0].ActualLength}, []int{8}) {
		t.Errorf("iso packet actual = %d, want 8", iso.Packets()[0].ActualLength)
	}
}

// TestSubmitIsoValidation checks the iso-specific validation and URB setup: a
// negative packet length and an endpoint whose direction bit disagrees with dir
// are rejected, the URB is scheduled ISO_ASAP, and Packets returns a copy.
func TestSubmitIsoValidation(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	if _, err := h.SubmitIso(0x81, DirectionIn, make([]byte, 8), []int{4, -1}); err == nil {
		t.Error("negative packet length accepted")
	}
	if _, err := h.SubmitIso(0x81, DirectionOut, make([]byte, 8), []int{4}); err == nil {
		t.Error("IN endpoint with DirectionOut accepted")
	}

	tr, err := h.SubmitIso(0x81, DirectionIn, make([]byte, 8), []int{4, 4})
	if err != nil {
		t.Fatal(err)
	}
	if tr.urb.Flags&usbfs.URBISOASAP == 0 {
		t.Errorf("urb.Flags = %#x, want ISO_ASAP set", tr.urb.Flags)
	}
	fake.complete(tr.urb, 0, 8)
	<-tr.Done()
	p := tr.Packets()
	p[0].Length = 99
	if tr.Packets()[0].Length != 4 {
		t.Error("Packets returned the transfer's own slice, not a copy")
	}
	if tr.PacketBuffer(2) != nil {
		t.Error("PacketBuffer(2) on a two-packet transfer, want nil")
	}
}
