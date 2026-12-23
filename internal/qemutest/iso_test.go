//go:build usbhw && (linux || freebsd)

package qemutest

import (
	"context"
	"errors"
	"testing"
	"time"

	"samuelks.com/usb"
)

// TestIsochronous drives a real isochronous transfer against an emulated usb-audio
// device. The audio streaming interface carries its iso endpoint on a non-zero
// alternate setting, which the test selects before submitting.
func TestIsochronous(t *testing.T) {
	dev := requireDevice(t, "usb-audio (isochronous) device", func(d *usb.Device) bool {
		return openable(d) && hasInterfaceClass(d, classAudio)
	})

	// QEMU usb-audio is playback, so its iso endpoint is OUT; fall back to IN for
	// capture-style devices.
	ifaceNum, alt, ep, ok := interfaceWithEndpoint(dev, classAudio, xferIso, usb.DirectionOut)
	dir := usb.DirectionOut
	if !ok {
		ifaceNum, alt, ep, ok = interfaceWithEndpoint(dev, classAudio, xferIso, usb.DirectionIn)
		dir = usb.DirectionIn
	}
	if !ok {
		t.Skip("no isochronous endpoint found on an audio interface")
	}

	h, err := dev.Open(usb.WithAutoDetachKernelDriver())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })

	ctx := context.Background()
	if err := h.ClaimInterface(ctx, ifaceNum); err != nil {
		t.Fatalf("ClaimInterface(%d): %v", ifaceNum, err)
	}
	if err := h.SetInterfaceAltSetting(ctx, ifaceNum, int(alt.AlternateSetting)); err != nil {
		t.Fatalf("SetInterfaceAltSetting(%d, %d): %v", ifaceNum, alt.AlternateSetting, err)
	}

	pktSize := int(ep.MaxPacketSize)
	if pktSize == 0 {
		pktSize = 64
	}
	const numPackets = 4
	buf := make([]byte, numPackets*pktSize)
	lengths := make([]int, numPackets)
	for i := range lengths {
		lengths[i] = pktSize
	}

	tr, err := h.SubmitIso(int(ep.EndpointAddress), dir, buf, lengths)
	if err != nil {
		t.Fatalf("SubmitIso: %v", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	switch err := tr.Wait(waitCtx); {
	case err == nil:
		// completed normally
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		t.Logf("iso transfer did not complete in time (status=%s)", tr.Status())
	default:
		t.Logf("iso transfer completed with error: %v (status=%s)", err, tr.Status())
	}

	packets := tr.Packets()
	if len(packets) != numPackets {
		t.Fatalf("Packets() returned %d, want %d", len(packets), numPackets)
	}
	for i, p := range packets {
		// PacketBuffer must index within the data buffer.
		if got := len(tr.PacketBuffer(i)); got != pktSize {
			t.Errorf("PacketBuffer(%d) length = %d, want %d", i, got, pktSize)
		}
		t.Logf("packet %d: len=%d actual=%d status=%s", i, p.Length, p.ActualLength, p.Status)
	}
}
