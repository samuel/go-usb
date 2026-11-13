package usb

import (
	"slices"
	"testing"
)

func TestAllocFreeStreams(t *testing.T) {
	fake := &fakeDevice{allocStreamsRet: 4}
	h := newTestHandle(fake, false)

	n, err := h.AllocStreams(4, []int{0x81, 0x02})
	if err != nil {
		t.Fatal(err)
	}
	if n != 4 {
		t.Errorf("AllocStreams returned %d, want 4", n)
	}
	if fake.allocStreamsNum != 4 {
		t.Errorf("forwarded numStreams = %d, want 4", fake.allocStreamsNum)
	}
	if !slices.Equal(fake.allocStreamsEPs, []byte{0x81, 0x02}) {
		t.Errorf("forwarded endpoints = % x, want 81 02", fake.allocStreamsEPs)
	}

	if err := h.FreeStreams([]int{0x81, 0x02}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fake.freeStreamsEPs, []byte{0x81, 0x02}) {
		t.Errorf("freed endpoints = % x, want 81 02", fake.freeStreamsEPs)
	}
}

func TestSubmitBulkStream(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	tr, err := h.SubmitBulkStream(0x81, DirectionIn, 3, make([]byte, 16))
	if err != nil {
		t.Fatal(err)
	}
	// A stream transfer is a bulk URB carrying the stream id in the
	// number_of_packets/stream_id union field.
	if tr.urb.Type != 3 { // URBTypeBulk
		t.Errorf("urb.Type = %d, want 3 (bulk)", tr.urb.Type)
	}
	if tr.urb.NumberOfPackets != 3 {
		t.Errorf("urb stream id (NumberOfPackets) = %d, want 3", tr.urb.NumberOfPackets)
	}
	fake.complete(tr.urb, 0, 16)
	n, err := tr.Wait(t.Context())
	if n != 16 || err != nil {
		t.Errorf("Wait = (%d, %v), want (16, nil)", n, err)
	}
}

func TestStreamsAfterClose(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := h.AllocStreams(4, []int{0x81}); err == nil {
		t.Error("AllocStreams after close should error")
	}
}
