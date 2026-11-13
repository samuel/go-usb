//go:build darwin && usbhw

package usb

import (
	"context"
	"errors"
	"testing"
	"time"
)

// openIdleIn finds a claimable interface with an IN endpoint on which a
// submitted transfer stays in flight, so teardown can be exercised against it.
// It returns the open handle, the claimed interface, and the endpoint number,
// and skips when no such device is attached.
func openIdleIn(t *testing.T) (*DeviceHandle, int, int) {
	t.Helper()
	ctx := context.Background()
	roots, err := NewContext().EnumerateDevices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range allDevices(roots) {
		if d.DevPath == "" {
			continue
		}
		h, err := d.Open()
		if err != nil {
			continue
		}
		for ifaceNum := range 8 {
			if err := h.ClaimInterface(ctx, ifaceNum); err != nil {
				continue
			}
			for _, ep := range []int{1, 2, 3} {
				tr, err := h.SubmitBulk(ep, DirectionIn, make([]byte, 64))
				if err != nil {
					continue
				}
				select {
				case <-tr.Done():
					continue // data is flowing; not idle
				case <-time.After(100 * time.Millisecond):
				}
				wctx, cancel := context.WithTimeout(ctx, time.Second)
				_, _ = tr.Wait(wctx) // cancels the probe
				cancel()
				t.Logf("using %04x:%04x interface %d endpoint %#x", d.VendorID, d.ProductID, ifaceNum, 0x80|ep)
				return h, ifaceNum, ep
			}
			_ = h.ReleaseInterface(ctx, ifaceNum)
		}
		_ = h.Close()
	}
	t.Skip("no device with a claimable interface and an idle IN endpoint")
	return nil, 0, 0
}

// requireCancelled waits for a transfer that teardown must already have
// completed, and checks that it was cancelled.
func requireCancelled(t *testing.T, tr *Transfer) {
	t.Helper()
	select {
	case <-tr.Done():
	default:
		t.Fatal("transfer still pending after teardown returned")
	}
	if tr.Status() != TransferCancelled {
		t.Errorf("status = %v, want cancelled", tr.Status())
	}
}

// Close must complete every in-flight transfer before returning. The aborted
// completion is delivered through the run loop well within drainTimeout, rather
// than being force-completed after it.
func TestCloseCompletesInflight(t *testing.T) {
	h, _, ep := openIdleIn(t)
	var trs []*Transfer
	for range 3 {
		tr, err := h.SubmitBulk(ep, DirectionIn, make([]byte, 64))
		if err != nil {
			t.Fatal(err)
		}
		trs = append(trs, tr)
	}
	start := time.Now()
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	t.Logf("Close took %v", elapsed)
	if elapsed >= drainTimeout {
		t.Errorf("Close took %v; the aborted completions never arrived and were force-completed", elapsed)
	}
	for _, tr := range trs {
		requireCancelled(t, tr)
		if _, err := tr.Result(); !errors.Is(err, ErrHandleClosed) {
			t.Errorf("transfer aborted by Close = %v, want ErrHandleClosed", err)
		}
		if err := tr.Cancel(); err != nil {
			t.Errorf("Cancel after Close = %v, want nil", err)
		}
	}
}

// ReleaseInterface must complete the interface's in-flight transfers, and a
// later Cancel must not touch the released interface.
func TestReleaseInterfaceCompletesInflight(t *testing.T) {
	h, ifaceNum, ep := openIdleIn(t)
	defer h.Close() //nolint:errcheck // test cleanup; the test checks Close elsewhere
	ctx := context.Background()
	tr, err := h.SubmitBulk(ep, DirectionIn, make([]byte, 64))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.ReleaseInterface(ctx, ifaceNum); err != nil {
		t.Fatal(err)
	}
	requireCancelled(t, tr)
	if err := tr.Cancel(); err != nil {
		t.Errorf("Cancel after ReleaseInterface = %v, want nil", err)
	}

	// The interface can be claimed and used again after its source came off the
	// run loop.
	if err := h.ClaimInterface(ctx, ifaceNum); err != nil {
		t.Fatal(err)
	}
	tr, err = h.SubmitBulk(ep, DirectionIn, make([]byte, 64))
	if err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := tr.Wait(wctx); tr.Status() != TransferCancelled {
		t.Errorf("Wait after reclaim = %v (status %v), want a deadline cancel", err, tr.Status())
	}
}

// SetConfiguration must refuse while an interface is claimed, since it would
// leave the claimed interface stale.
func TestSetConfigurationRefusedWhileClaimed(t *testing.T) {
	h, _, _ := openIdleIn(t)
	defer h.Close() //nolint:errcheck // test cleanup
	ctx := context.Background()
	cfg, err := h.ActiveConfiguration(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.SetConfiguration(ctx, cfg); err == nil {
		t.Error("SetConfiguration with a claimed interface succeeded, want an error")
	}
}

// SetInterfaceAltSetting rediscovers the interface's pipes, so its endpoints
// stay usable afterwards.
func TestSetAltSettingKeepsPipes(t *testing.T) {
	h, ifaceNum, ep := openIdleIn(t)
	defer h.Close() //nolint:errcheck // test cleanup
	ctx := context.Background()
	if err := h.SetInterfaceAltSetting(ctx, ifaceNum, 0); err != nil {
		t.Fatal(err)
	}
	tr, err := h.SubmitBulk(ep, DirectionIn, make([]byte, 64))
	if err != nil {
		t.Fatalf("SubmitBulk after SetInterfaceAltSetting: %v", err)
	}
	wctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	_, _ = tr.Wait(wctx)
}

// ClearHalt clears both ends of the pipe through ClearPipeStallBothEnds, so the
// call must succeed on an endpoint that is not stalled and leave it usable.
func TestClearHaltBothEnds(t *testing.T) {
	h, _, ep := openIdleIn(t)
	defer h.Close() //nolint:errcheck // test cleanup
	ctx := context.Background()
	if err := h.ClearHalt(ctx, 0x80|ep); err != nil {
		t.Fatalf("ClearHalt: %v", err)
	}
	tr, err := h.SubmitBulk(ep, DirectionIn, make([]byte, 64))
	if err != nil {
		t.Fatalf("SubmitBulk after ClearHalt: %v", err)
	}
	wctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	_, _ = tr.Wait(wctx)
}
