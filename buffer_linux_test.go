package usb

import (
	"errors"
	"testing"
)

func TestAllocDMABuffer(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)

	buf, err := h.AllocDMABuffer(256)
	if err != nil {
		t.Fatal(err)
	}
	if len(buf) != 256 {
		t.Errorf("DMA buffer len = %d, want 256", len(buf))
	}
	if !containsOp(fake.ops, "mmap") || fake.mmapLen != 256 {
		t.Errorf("expected mmap(256), ops=%v len=%d", fake.ops, fake.mmapLen)
	}
	if err := h.FreeDMABuffer(buf); err != nil {
		t.Fatal(err)
	}
	if fake.munmapCalls != 1 {
		t.Errorf("munmapCalls = %d, want 1", fake.munmapCalls)
	}
}

func TestAllocDMABufferErrors(t *testing.T) {
	if _, err := newTestHandle(&fakeDevice{}, false).AllocDMABuffer(0); err == nil {
		t.Error("AllocDMABuffer(0) should error")
	}

	// The kernel-can't-provide path surfaces the error so the caller can fall back.
	wantErr := errors.New("nomem")
	fake := &fakeDevice{mmapErr: wantErr}
	if _, err := newTestHandle(fake, false).AllocDMABuffer(64); !errors.Is(err, wantErr) {
		t.Errorf("AllocDMABuffer error = %v, want it to wrap %v", err, wantErr)
	}

	// After Close, allocation is rejected.
	h := newTestHandle(&fakeDevice{}, false)
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := h.AllocDMABuffer(64); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("AllocDMABuffer after close = %v, want ErrHandleClosed", err)
	}
}

// BenchmarkURBPool shows the URB pool keeps the submit/complete cycle's URB
// allocation-free (0 allocs/op once warm).
func BenchmarkURBPool(b *testing.B) {
	h := newTestHandle(&fakeDevice{}, false)
	b.ReportAllocs()
	for range b.N {
		u := h.getURB()
		h.putURB(u)
	}
}
