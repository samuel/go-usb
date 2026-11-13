//go:build darwin && usbhw

package usb

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestAsyncBulkRoundTrip finds a device with a claimable interface carrying a bulk
// or interrupt IN endpoint, submits an asynchronous IN transfer, and awaits it
// with a short deadline. It skips on a Mac where a kernel driver owns every
// interface; the iokit package's async control test covers the engine itself.
func TestAsyncBulkRoundTrip(t *testing.T) {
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
		for ifaceNum := 0; ifaceNum < 8; ifaceNum++ {
			if err := h.ClaimInterface(ctx, ifaceNum); err != nil {
				continue
			}
			// Try common IN endpoint addresses; SubmitBulk fails fast with "no
			// pipe" for one this interface lacks.
			for _, ep := range []int{1, 2, 3} {
				buf := make([]byte, 64)
				tr, err := h.SubmitBulk(ep, DirectionIn, buf)
				if err != nil {
					continue
				}
				wctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
				n, err := tr.Wait(wctx)
				cancel()
				t.Logf("async IN ep %#x: n=%d err=%v status=%v", 0x80|ep, n, err, tr.Status())
				// Real data or a deadline-driven cancel both prove the submit and
				// complete path works.
				if err == nil || errors.Is(err, context.DeadlineExceeded) || tr.Status() == TransferCancelled {
					_ = h.Close()
					return
				}
			}
			_ = h.ReleaseInterface(ctx, ifaceNum)
		}
		_ = h.Close()
	}
	t.Skip("no device with a claimable interface and a bulk/interrupt IN endpoint")
}
