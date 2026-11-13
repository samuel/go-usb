//go:build usbhw && linux

package qemutest

import (
	"context"
	"testing"
	"time"

	"samuelks.com/usb"
)

// uasInterface returns the device's UAS alternate setting, if any. UAS over xHCI
// is what exercises USB 3.0 bulk streams.
func uasInterface(d *usb.Device) (*usb.InterfaceDescriptor, bool) {
	if d == nil || d.Descriptor == nil {
		return nil, false
	}
	for _, cfg := range d.Descriptor.Configurations {
		for _, ci := range cfg.Interfaces {
			for _, alt := range ci.AltSettings {
				if alt.InterfaceClass == classMassStorage && alt.InterfaceSubclass == 0x06 && alt.InterfaceProtocol == 0x62 {
					return alt, true
				}
			}
		}
	}
	return nil, false
}

// TestBulkStreams exercises the stream allocation ioctls and the stream-carrying
// URB submit path against an emulated usb-uas device on a SuperSpeed bus. It skips
// when the device or kernel does not support streams.
func TestBulkStreams(t *testing.T) {
	dev := requireDevice(t, "usb-uas (bulk streams) device", func(d *usb.Device) bool {
		_, ok := uasInterface(d)
		return openable(d) && ok
	})
	alt, _ := uasInterface(dev)

	// Collect only the stream-capable bulk endpoints. A SuperSpeed endpoint
	// companion is present only when the device enumerated at SuperSpeed, and the
	// low 5 bits of its Attributes are the MaxStreams exponent, so a non-zero
	// value means the endpoint advertises stream support.
	//
	// This is the same condition the kernel's usb_alloc_streams() requires, so it
	// both gates the test on real support and excludes bulk endpoints without it,
	// such as the UAS command pipe: the ioctl rejects the whole request with
	// EINVAL if any listed endpoint has a zero-MaxStreams companion.
	var streamEps []int
	inEp := -1
	for _, ep := range alt.Endpoints {
		if ep.Attributes&0x03 != xferBulk {
			continue
		}
		if ep.Companion == nil || ep.Companion.Attributes&0x1f == 0 {
			continue
		}
		streamEps = append(streamEps, int(ep.EndpointAddress))
		if ep.EndpointAddress&0x80 != 0 && inEp < 0 {
			inEp = int(ep.EndpointAddress)
		}
	}
	if len(streamEps) == 0 {
		t.Skip("UAS interface advertises no stream-capable bulk endpoints (device not SuperSpeed or MaxStreams=0)")
	}

	h, err := dev.Open(usb.WithAutoDetachKernelDriver())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })

	ctx := context.Background()
	if err := h.ClaimInterface(ctx, int(alt.InterfaceNumber)); err != nil {
		t.Fatalf("ClaimInterface(%d): %v", alt.InterfaceNumber, err)
	}

	const wantStreams = 16
	n, err := h.AllocStreams(wantStreams, streamEps)
	if err != nil {
		// The endpoints advertised stream support, so allocation should succeed. A
		// failure points at the request building or a genuine regression rather
		// than an unsupported environment, so fail rather than skip.
		t.Fatalf("AllocStreams(%d, %v): %v", wantStreams, streamEps, err)
	}
	if n == 0 {
		t.Skip("device allocated 0 streams (no SuperSpeed stream support)")
	}
	t.Logf("allocated %d streams across %d endpoints", n, len(streamEps))
	// Free the streams before the handle closes and before any URB outlives them.
	t.Cleanup(func() { _ = h.FreeStreams(streamEps) })

	if inEp < 0 {
		return // allocating and freeing alone already exercised the ioctls
	}
	// Submit a read on a stream with no preceding command, so it will not complete
	// on its own, then cancel it, exercising the stream-carrying URB and the
	// discard and reap path.
	tr, err := h.SubmitBulkStream(inEp, usb.DirectionIn, 1, make([]byte, 64))
	if err != nil {
		t.Fatalf("SubmitBulkStream: %v", err)
	}
	if err := tr.Cancel(); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	select {
	case <-tr.Done():
		if s := tr.Status(); s != usb.TransferCancelled {
			t.Logf("stream URB completed with status %s", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cancelled stream URB")
	}
}
