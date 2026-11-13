package usb

import (
	"context"
	"errors"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
	"samuelks.com/usb/internal/usbfs"
)

func TestSubmitBulkCompleted(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)

	buf := make([]byte, 16)
	tr, err := h.SubmitBulk(0x81, DirectionIn, buf)
	if err != nil {
		t.Fatal(err)
	}
	if !containsOp(fake.ops, "startasync") {
		t.Error("first submit should start the async event loop")
	}
	if !containsOp(fake.ops, "submit") {
		t.Error("expected a URB submission")
	}
	if tr.urb.Type != 3 || tr.urb.Endpoint != 0x81 || tr.urb.BufferLength != 16 {
		t.Errorf("urb = %+v, want bulk(3) ep 0x81 len 16", tr.urb)
	}
	select {
	case <-tr.Done():
		t.Fatal("transfer reported done before completion")
	default:
	}

	fake.complete(tr.urb, 0, 8) // success, a short read of 8 of 16 bytes
	<-tr.Done()
	n, err := tr.Result()
	if n != 8 || err != nil {
		t.Errorf("Result = (%d, %v), want (8, nil)", n, err)
	}
	if tr.Status() != TransferCompleted {
		t.Errorf("Status = %v, want completed", tr.Status())
	}
}

func TestTransferStall(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	tr, err := h.SubmitInterrupt(0x83, DirectionIn, make([]byte, 8))
	if err != nil {
		t.Fatal(err)
	}
	if tr.urb.Type != 1 {
		t.Errorf("interrupt urb Type = %d, want 1", tr.urb.Type)
	}
	fake.complete(tr.urb, -int32(unix.EPIPE), 0)
	<-tr.Done()
	if tr.Status() != TransferStall {
		t.Errorf("Status = %v, want stall", tr.Status())
	}
	if _, err := tr.Result(); !errors.Is(err, ErrTransferStall) {
		t.Errorf("err = %v, want ErrTransferStall", err)
	}
}

func TestTransferCancel(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	tr, err := h.SubmitBulk(0x02, DirectionOut, []byte{1, 2, 3})
	if err != nil {
		t.Fatal(err)
	}
	// Capture the URB before completion: complete returns it to the pool and
	// clears tr.urb, so the poller-completion below must use the captured copy.
	urb := tr.urb
	if err := tr.Cancel(); err != nil {
		t.Fatal(err)
	}
	if !containsOp(fake.ops, "discard") {
		t.Error("Cancel should issue a discard")
	}
	// Cancel must not itself complete the transfer.
	select {
	case <-tr.Done():
		t.Fatal("Cancel must not complete the transfer; the poller does")
	default:
	}
	// The poller reaps the discarded URB as -ECONNRESET.
	fake.complete(urb, -int32(unix.ECONNRESET), 0)
	<-tr.Done()
	if tr.Status() != TransferCancelled {
		t.Errorf("Status = %v, want cancelled", tr.Status())
	}
	if tr.urb != nil {
		t.Error("completed transfer should release its URB (tr.urb == nil)")
	}
	// A second completion, such as from a racing drain, does nothing.
	fake.complete(urb, 0, 99)
	if n, _ := tr.Result(); n != 0 {
		t.Errorf("double-complete changed result to %d", n)
	}
	// Cancelling a completed transfer issues no further discard.
	discards := 0
	for _, op := range fake.ops {
		if op == "discard" {
			discards++
		}
	}
	if err := tr.Cancel(); err != nil {
		t.Errorf("Cancel after completion = %v, want nil", err)
	}
	got := 0
	for _, op := range fake.ops {
		if op == "discard" {
			got++
		}
	}
	if got != discards {
		t.Errorf("Cancel after completion issued another discard (%d -> %d)", discards, got)
	}
}

// TestURBPoolResetsOnGet checks that a URB returned to the pool dirty comes back
// zeroed, so a recycled URB never leaks stale completion state into a new
// transfer. Reuse itself is covered by BenchmarkURBPool, since sync.Pool
// guarantees no pointer identity to assert on.
func TestURBPoolResetsOnGet(t *testing.T) {
	h := newTestHandle(&fakeDevice{}, false)
	u := h.getURB()
	u.Status = 7
	u.ActualLength = 99
	u.UserContext = 42
	u.Endpoint = 0x81
	h.putURB(u)
	got := h.getURB()
	if *got != (usbfs.URB{}) {
		t.Errorf("getURB returned a non-zeroed URB: %+v", got)
	}
	h.putURB(nil) // must not panic
}

// TestCancelCompleteRace hammers the path URB pooling makes delicate: a completion
// returns the URB to the pool, and a concurrent Cancel must not then discard a
// recycled URB. Run with -race.
func TestCancelCompleteRace(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	for range 200 {
		tr, err := h.SubmitBulk(0x81, DirectionIn, make([]byte, 8))
		if err != nil {
			t.Fatal(err)
		}
		u := tr.urb // capture before completion clears it
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _ = tr.Cancel() }()
		go func() { defer wg.Done(); fake.complete(u, 0, 8) }()
		wg.Wait()
		<-tr.Done()
	}
}

func TestWaitContextCancel(t *testing.T) {
	fake := &fakeDevice{discardCompletes: true}
	h := newTestHandle(fake, false)
	tr, err := h.SubmitBulk(0x81, DirectionIn, make([]byte, 8))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = tr.Wait(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Wait err = %v, want context.Canceled", err)
	}
	if tr.Status() != TransferCancelled {
		t.Errorf("Status = %v, want cancelled", tr.Status())
	}
}

func TestWaitCompletesNormally(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	tr, err := h.SubmitBulk(0x81, DirectionIn, make([]byte, 8))
	if err != nil {
		t.Fatal(err)
	}
	fake.complete(tr.urb, 0, 4)
	n, err := tr.Wait(context.Background())
	if n != 4 || err != nil {
		t.Errorf("Wait = (%d, %v), want (4, nil)", n, err)
	}
}

func TestTransferDisconnect(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	tr, err := h.SubmitBulk(0x81, DirectionIn, make([]byte, 8))
	if err != nil {
		t.Fatal(err)
	}
	fake.complete(tr.urb, -int32(unix.ENODEV), 0)
	<-tr.Done()
	if tr.Status() != TransferNoDevice {
		t.Errorf("Status = %v, want no device", tr.Status())
	}
	if _, err := tr.Result(); !errors.Is(err, ErrNoDevice) || !errors.Is(err, unix.ENODEV) {
		t.Errorf("err = %v, want ErrNoDevice wrapping ENODEV", err)
	}
}

func TestSubmitAfterClose(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := h.SubmitBulk(0x81, DirectionIn, make([]byte, 4)); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("SubmitBulk after close = %v, want ErrHandleClosed", err)
	}
}

func TestSubmitErrorUnregisters(t *testing.T) {
	fake := &fakeDevice{submitErr: unix.ENODEV}
	h := newTestHandle(fake, false)
	if _, err := h.SubmitBulk(0x81, DirectionIn, make([]byte, 4)); err == nil {
		t.Fatal("expected submit error")
	}
	// A failed submit must not leave the transfer registered.
	h.amu.Lock()
	n := len(h.transfers)
	h.amu.Unlock()
	if n != 0 {
		t.Errorf("transfers map has %d entries after failed submit, want 0", n)
	}
}

// TestTransferIDWrap checks that transfer ids survive wrapping the uintptr that
// carries them in URB.UserContext, as happens after 2^32 submits on 32-bit
// hosts: 0 and ids still in flight are skipped, and every completion reaches
// its own transfer.
func TestTransferIDWrap(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	submit := func() *Transfer {
		t.Helper()
		tr, err := h.SubmitBulk(0x81, DirectionIn, make([]byte, 8))
		if err != nil {
			t.Fatal(err)
		}
		return tr
	}

	long := submit() // stays in flight across the wrap
	if long.urb.UserContext != 1 {
		t.Fatalf("first id = %d, want 1", long.urb.UserContext)
	}
	h.nextID = ^uintptr(0) - 1
	a, b := submit(), submit()
	if a.urb.UserContext != ^uintptr(0) {
		t.Errorf("id before wrap = %#x, want %#x", a.urb.UserContext, ^uintptr(0))
	}
	if b.urb.UserContext != 2 {
		t.Errorf("id after wrap = %d, want 2 (0 and the in-flight 1 skipped)", b.urb.UserContext)
	}

	for _, tr := range []*Transfer{b, a, long} {
		fake.complete(tr.urb, 0, 4)
		select {
		case <-tr.Done():
		default:
			t.Fatal("completion did not reach its transfer")
		}
		if n, err := tr.Result(); n != 4 || err != nil {
			t.Errorf("Result = (%d, %v), want (4, nil)", n, err)
		}
	}
}

// TestEndpointDirectionMismatch checks that every transfer entry point rejects
// an IN endpoint address paired with DirectionOut instead of silently doing an
// IN transfer.
func TestEndpointDirectionMismatch(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	ctx := context.Background()
	if _, err := h.SubmitBulk(0x81, DirectionOut, make([]byte, 4)); err == nil {
		t.Error("SubmitBulk accepted 0x81 with DirectionOut")
	}
	if _, err := h.SubmitInterrupt(0x82, DirectionOut, make([]byte, 4)); err == nil {
		t.Error("SubmitInterrupt accepted 0x82 with DirectionOut")
	}
	if _, err := h.SubmitBulkStream(0x81, DirectionOut, 1, make([]byte, 4)); err == nil {
		t.Error("SubmitBulkStream accepted 0x81 with DirectionOut")
	}
	if _, err := h.BulkTransfer(ctx, 0x81, DirectionOut, make([]byte, 4)); err == nil {
		t.Error("BulkTransfer accepted 0x81 with DirectionOut")
	}
	if _, err := h.InterruptTransfer(ctx, 0x81, DirectionOut, make([]byte, 4)); err == nil {
		t.Error("InterruptTransfer accepted 0x81 with DirectionOut")
	}
	if containsOp(fake.ops, "submit") {
		t.Errorf("a rejected transfer still reached the device: ops=%v", fake.ops)
	}
}
