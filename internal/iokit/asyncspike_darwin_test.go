//go:build darwin && usbhw

package iokit

import (
	"runtime"
	"testing"
	"time"
	"unsafe"
)

// TestSpikeAsyncControl opens a device, starts a standalone run-loop thread with
// the device's async event source, submits an asynchronous GET_DESCRIPTOR via
// DeviceRequestAsyncTO, and waits for the completion callback to fire on the
// run-loop thread.
func TestSpikeAsyncControl(t *testing.T) {
	roots, err := Enumerate()
	if err != nil {
		t.Fatal(err)
	}
	locs := locationIDs(roots)
	if len(locs) == 0 {
		t.Skip("no USB devices present")
	}

	for _, loc := range locs {
		d, err := OpenDevice(loc)
		if err != nil {
			continue
		}
		defer d.Close() //nolint:errcheck // test cleanup; a close error is not actionable

		source, err := d.createAsyncEventSource()
		if err != nil {
			t.Fatalf("createAsyncEventSource: %v", err)
		}
		var rl runLoop
		if err := rl.start(source); err != nil {
			t.Fatalf("runLoop.start: %v", err)
		}
		defer rl.stop()

		type result struct {
			res uint32
			n   int
		}
		ch := make(chan result, 1)
		// IOKit writes the request block and buffer asynchronously, so pin them.
		var pinner runtime.Pinner
		defer pinner.Unpin()
		buf := make([]byte, 18)
		req := &ioUSBDevRequestTO{
			bmRequestType:     0x80,
			bRequest:          0x06,
			wValue:            0x0100,
			wLength:           18,
			pData:             uintptr(unsafe.Pointer(&buf[0])),
			noDataTimeout:     controlTimeoutMs,
			completionTimeout: controlTimeoutMs,
		}
		pinner.Pin(req)
		pinner.Pin(&buf[0])
		id := registerCompletion(func(res uint32, n int) {
			ch <- result{res, n}
		})
		if kr := callIface(d.dev, vtDeviceRequestAsyncTO, uintptr(unsafe.Pointer(req)), asyncCallbackFunc(), uintptr(id)); kr != kernSuccess {
			unregisterCompletion(id)
			t.Fatalf("DeviceRequestAsyncTO: IOReturn %#x", uint32(kr))
		}
		select {
		case r := <-ch:
			if r.res != 0 {
				t.Fatalf("async control completed with IOReturn %#x", uint32(r.res))
			}
			if buf[1] != 0x01 {
				t.Fatalf("not a device descriptor: bDescriptorType=%d", buf[1])
			}
			vid := uint16(buf[8]) | uint16(buf[9])<<8
			t.Logf("async control OK: n=%d VID=%04x", r.n, vid)
		case <-time.After(3 * time.Second):
			t.Fatal("async control transfer did not complete (callback never fired)")
		}
		return
	}
	t.Skip("no openable device")
}
