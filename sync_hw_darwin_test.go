//go:build darwin && usbhw

package usb

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A sync read on an idle endpoint ends at the ctx deadline instead of blocking
// forever.
func TestSyncReadDeadline(t *testing.T) {
	h, _, ep := openIdleIn(t)
	defer h.Close() //nolint:errcheck // test cleanup
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	n, err := h.BulkTransfer(ctx, ep, DirectionIn, make([]byte, 64))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("BulkTransfer = (%d, %v), want DeadlineExceeded", n, err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("BulkTransfer took %v past a 150ms deadline", elapsed)
	}
}

// Plain cancellation, with no deadline, ends a blocked sync read.
func TestSyncReadCancel(t *testing.T) {
	h, _, ep := openIdleIn(t)
	defer h.Close() //nolint:errcheck // test cleanup
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		_, err := h.BulkTransfer(ctx, ep, DirectionIn, make([]byte, 64))
		errc <- err
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("BulkTransfer = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not end the sync read")
	}
}

// A blocked sync read holds no handle lock: control transfers proceed while it
// waits, and Close ends it.
func TestSyncReadDoesNotBlockHandle(t *testing.T) {
	h, _, ep := openIdleIn(t)
	errc := make(chan error, 1)
	go func() {
		_, err := h.BulkTransfer(context.Background(), ep, DirectionIn, make([]byte, 64))
		errc <- err
	}()
	time.Sleep(100 * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	desc := make([]byte, 18)
	if n, err := h.ControlTransfer(ctx, 0x80, 0x06, 0x0100, 0, desc); err != nil || n != 18 {
		t.Errorf("ControlTransfer during a blocked read = (%d, %v), want (18, nil)", n, err)
	}
	if _, err := h.ActiveConfiguration(ctx); err != nil {
		t.Errorf("ActiveConfiguration during a blocked read: %v", err)
	}

	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errc:
		if !errors.Is(err, ErrHandleClosed) {
			t.Errorf("the blocked read ended by Close = %v, want ErrHandleClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not end the blocked sync read")
	}
}

// A sync control transfer honors an already-cancelled ctx without issuing the
// request, and completes normally with a deadline.
func TestSyncControlContext(t *testing.T) {
	h, _, _ := openIdleIn(t)
	defer h.Close() //nolint:errcheck // test cleanup
	done, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := h.ControlTransfer(done, 0x80, 0x06, 0x0100, 0, make([]byte, 18)); !errors.Is(err, context.Canceled) {
		t.Errorf("ControlTransfer with a cancelled ctx = %v, want context.Canceled", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if n, err := h.ControlTransfer(ctx, 0x80, 0x06, 0x0100, 0, make([]byte, 18)); err != nil || n != 18 {
		t.Errorf("ControlTransfer = (%d, %v), want (18, nil)", n, err)
	}
}
