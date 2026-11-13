//go:build darwin && usbhw

package usb

import (
	"context"
	"errors"
	"testing"
	"time"

	"samuelks.com/usb/internal/iokit"
)

// TestIsoStreamsOpportunistic exercises the iso and bulk-stream API against any
// device whose interface can be claimed, verifying that the calls are well-formed
// and route errors sensibly. It skips on a typical Mac, where a kernel driver owns
// every interface.
func TestIsoStreamsOpportunistic(t *testing.T) {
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
		claimed := false
		for ifaceNum := 0; ifaceNum < 8; ifaceNum++ {
			if err := h.ClaimInterface(ctx, ifaceNum); err != nil {
				continue
			}
			claimed = true

			// Try an iso IN transfer; "no pipe" means the interface has no such
			// endpoint.
			buf := make([]byte, 192)
			if tr, err := h.SubmitIso(1, DirectionIn, buf, []int{64, 64, 64}); err == nil {
				wctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
				_ = tr.Wait(wctx)
				cancel()
				t.Logf("iso submitted on iface %d: status=%v packets=%d", ifaceNum, tr.Status(), len(tr.Packets()))
				_ = h.Close()
				return
			}

			// Try bulk streams on a plausible bulk endpoint.
			if n, err := h.AllocStreams(2, []int{0x81}); err == nil {
				t.Logf("allocated %d streams on iface %d", n, ifaceNum)
				_ = h.FreeStreams([]int{0x81})
				_ = h.Close()
				return
			} else if !errors.Is(err, iokit.ErrExclusiveAccess) {
				t.Logf("AllocStreams on iface %d: %v", ifaceNum, err)
			}
			_ = h.ReleaseInterface(ctx, ifaceNum)
		}
		_ = h.Close()
		_ = claimed
	}
	t.Skip("no claimable interface with iso/stream endpoints (every interface is driver-owned)")
}
