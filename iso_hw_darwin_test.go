//go:build darwin && usbhw

package usb

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestIsoAudioCapture captures the USB audio device USB_ISO_DEVICE names
// (vvvv:pppp; a webcam microphone works), selects an alternate setting of its
// streaming interface with an isochronous IN endpoint, and checks frame
// scheduling, per-packet lengths and status, and cancellation.
func TestIsoAudioCapture(t *testing.T) {
	d := captureDevice(t, "USB_ISO_DEVICE")
	ctx := context.Background()
	cfg, err := d.ConfigDescriptorByValue(1)
	if err != nil {
		t.Fatal(err)
	}
	var alt *InterfaceDescriptor
	var ep *EndpointDescriptor
find:
	for _, ci := range cfg.Interfaces {
		for _, a := range ci.AltSettings {
			if a.InterfaceClass != 0x01 || a.InterfaceSubclass != 0x02 {
				continue
			}
			for _, e := range a.Endpoints {
				if e.EndpointAddress&0x80 != 0 && e.Attributes&0x03 == 0x01 {
					alt, ep = a, e
					break find
				}
			}
		}
	}
	if alt == nil {
		t.Fatalf("%04x:%04x has no audio streaming interface with an iso IN endpoint", d.VendorID, d.ProductID)
	}
	iface, addr, mps := int(alt.InterfaceNumber), int(ep.EndpointAddress), int(ep.MaxPacketSize&0x7ff)
	t.Logf("interface %d alt %d endpoint %#x, %d-byte packets, bInterval %d", iface, alt.AlternateSetting, addr, mps, ep.Interval)

	h, err := d.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close() //nolint:errcheck // test cleanup
	if err := h.DetachKernelDriverAndClaimInterface(ctx, iface); err != nil {
		t.Fatal(err)
	}
	if err := h.SetInterfaceAltSetting(ctx, iface, int(alt.AlternateSetting)); err != nil {
		t.Fatal(err)
	}
	defer h.SetInterfaceAltSetting(ctx, iface, 0) //nolint:errcheck // best effort before Close

	const packets = 50
	lengths := make([]int, packets)
	for i := range lengths {
		lengths[i] = mps
	}
	for round := range 3 {
		start := time.Now()
		tr, err := h.SubmitIso(addr, DirectionIn, make([]byte, packets*mps), lengths)
		if err != nil {
			t.Fatal(err)
		}
		wctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err = tr.Wait(wctx)
		cancel()
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		total, completed := 0, 0
		for i, p := range tr.Packets() {
			if p.ActualLength > lengths[i] {
				t.Errorf("packet %d: %d bytes, more than the %d requested", i, p.ActualLength, lengths[i])
			}
			if p.Status == TransferCompleted {
				completed++
			}
			total += p.ActualLength
			if got := len(tr.PacketBuffer(i)); got != lengths[i] {
				t.Errorf("PacketBuffer(%d) is %d bytes", i, got)
			}
		}
		t.Logf("round %d: %d packets in %v, %d completed, %d bytes", round, packets, elapsed, completed, total)
		if completed != packets || total == 0 {
			t.Errorf("round %d: %d of %d packets completed, %d bytes", round, completed, packets, total)
		}
		// One packet per frame: 50 packets take about 50ms, plus the scheduling
		// latency.
		if elapsed < 40*time.Millisecond || elapsed > time.Second {
			t.Errorf("round %d: %d packets took %v", round, packets, elapsed)
		}
	}

	// Cancel a long transfer partway.
	long := make([]int, 1000)
	for i := range long {
		long[i] = mps
	}
	tr, err := h.SubmitIso(addr, DirectionIn, make([]byte, len(long)*mps), long)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	if err := tr.Cancel(); err != nil {
		t.Fatal(err)
	}
	if err := tr.Wait(ctx); !errors.Is(err, context.Canceled) || tr.Status() != TransferCancelled {
		t.Errorf("cancelled iso: err %v status %v", err, tr.Status())
	}
	cancelled := 0
	for _, p := range tr.Packets() {
		if p.Status != TransferCompleted {
			cancelled++
		}
	}
	t.Logf("cancel took %v; %d of %d packets not completed", time.Since(start), cancelled, len(long))
	if cancelled == 0 {
		t.Error("every packet of a cancelled 1s transfer completed")
	}
}
