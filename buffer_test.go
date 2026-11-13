package usb

import (
	"testing"
)

func TestBufferPoolGetSize(t *testing.T) {
	bp := NewBufferPool(64)
	if bp.Size() != 64 {
		t.Errorf("Size = %d, want 64", bp.Size())
	}
	b := bp.Get()
	if len(b) != 64 || cap(b) != 64 {
		t.Errorf("Get = len %d cap %d, want 64/64", len(b), cap(b))
	}
}

func TestBufferPoolReusesBacking(t *testing.T) {
	if raceEnabled {
		t.Skip("sync.Pool drops items under the race detector")
	}
	bp := NewBufferPool(128)
	b := bp.Get()
	first := &b[0]
	bp.Put(b)
	got := bp.Get()
	// No GC runs in this tiny test, so the pool hands back the same backing
	// array rather than allocating a new one.
	if &got[0] != first {
		t.Error("BufferPool did not reuse the backing array across Put/Get")
	}
}

func TestBufferPoolDropsWrongSize(t *testing.T) {
	bp := NewBufferPool(32)
	// A sub-sliced/wrong-capacity buffer must not be pooled (else a later Get
	// could hand out a buffer that is not 32 bytes).
	bp.Put(make([]byte, 8))
	b := bp.Get()
	if len(b) != 32 {
		t.Errorf("Get after putting a wrong-sized buffer = len %d, want 32", len(b))
	}
}

func TestNewBufferPoolPanicsOnZero(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("NewBufferPool(0) should panic")
		}
	}()
	NewBufferPool(0)
}

// A warm pool's Get/Put cycle allocates nothing. The race detector makes
// sync.Pool drop items at random, so the count is checked only without it.
func TestBufferPoolNoAllocs(t *testing.T) {
	if raceEnabled {
		t.Skip("sync.Pool drops items under the race detector")
	}
	bp := NewBufferPool(512)
	bp.Put(bp.Get())
	if n := testing.AllocsPerRun(1000, func() { bp.Put(bp.Get()) }); n != 0 {
		t.Errorf("Get/Put = %v allocs per cycle, want 0", n)
	}
}

func BenchmarkBufferPool(b *testing.B) {
	bp := NewBufferPool(512)
	b.ReportAllocs()
	for b.Loop() {
		bp.Put(bp.Get())
	}
}
