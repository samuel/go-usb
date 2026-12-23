//go:build usbhw && (linux || freebsd)

package qemutest

import (
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
	"time"

	"samuelks.com/usb"
)

// endpointDir returns the data-phase direction encoded in an endpoint address.
func endpointDir(ep *usb.EndpointDescriptor) usb.Direction {
	return usb.Direction(ep.EndpointAddress & 0x80)
}

// TestDetachAttachKernelDriver exercises the real detach and attach ioctls against
// a HID interface the kernel has bound.
func TestDetachAttachKernelDriver(t *testing.T) {
	dev := requireDevice(t, "HID device", func(d *usb.Device) bool {
		return openable(d) && hasInterfaceClass(d, classHID)
	})
	ifaceNum, _, _, ok := interfaceWithEndpoint(dev, classHID, xferInterrupt, usb.DirectionIn)
	if !ok {
		t.Skip("HID device has no interrupt-IN endpoint")
	}

	h, err := dev.Open()
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })

	ctx := context.Background()
	driver, err := h.KernelDriver(ctx, ifaceNum)
	if err != nil {
		t.Fatalf("KernelDriver(%d): %v", ifaceNum, err)
	}
	if driver == "" {
		t.Skipf("no kernel driver bound to HID interface %d (usbhid not built in?) — nothing to detach", ifaceNum)
	}
	t.Logf("kernel driver before detach: %q", driver)
	if strings.IndexByte(driver, 0) >= 0 {
		t.Errorf("driver name contains NUL padding (not trimmed at C-string terminator): %q", driver)
	}

	if err := h.DetachKernelDriverAndClaimInterface(ctx, ifaceNum); err != nil {
		t.Fatalf("DetachKernelDriverAndClaimInterface(%d): %v", ifaceNum, err)
	}
	if err := h.ReleaseInterface(ctx, ifaceNum); err != nil {
		t.Errorf("ReleaseInterface(%d): %v", ifaceNum, err)
	}
	if err := h.AttachKernelDriver(ctx, ifaceNum); err != nil {
		t.Errorf("AttachKernelDriver(%d): %v", ifaceNum, err)
	}
}

// TestInterruptTransfer submits a real async interrupt IN URB on a HID endpoint
// and waits with a short deadline. An idle keyboard produces no report, so a clean
// timeout is an acceptable outcome alongside actual data.
func TestInterruptTransfer(t *testing.T) {
	dev := requireDevice(t, "HID device", func(d *usb.Device) bool {
		return openable(d) && hasInterfaceClass(d, classHID)
	})
	ifaceNum, _, ep, ok := interfaceWithEndpoint(dev, classHID, xferInterrupt, usb.DirectionIn)
	if !ok {
		t.Skip("HID device has no interrupt-IN endpoint")
	}

	h, err := dev.Open(usb.WithAutoDetachKernelDriver())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })
	if err := h.ClaimInterface(context.Background(), ifaceNum); err != nil {
		t.Fatalf("ClaimInterface(%d): %v", ifaceNum, err)
	}

	size := int(ep.MaxPacketSize)
	if size == 0 {
		size = 8
	}
	buf := make([]byte, size)
	tr, err := h.SubmitInterrupt(int(ep.EndpointAddress), endpointDir(ep), buf)
	if err != nil {
		t.Fatalf("SubmitInterrupt: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	n, err := tr.Wait(ctx)
	switch {
	case err == nil:
		t.Logf("interrupt transfer returned %d bytes", n)
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		t.Logf("interrupt transfer idle (clean timeout): status=%s", tr.Status())
	default:
		t.Fatalf("interrupt transfer failed: %v (status=%s)", err, tr.Status())
	}
}

// TestAsyncCancel submits an interrupt IN URB on an idle HID endpoint, which will
// not complete on its own, cancels it, and confirms the poller delivers a
// TransferCancelled completion.
func TestAsyncCancel(t *testing.T) {
	dev := requireDevice(t, "HID device", func(d *usb.Device) bool {
		return openable(d) && hasInterfaceClass(d, classHID)
	})
	ifaceNum, _, ep, ok := interfaceWithEndpoint(dev, classHID, xferInterrupt, usb.DirectionIn)
	if !ok {
		t.Skip("HID device has no interrupt-IN endpoint")
	}

	h, err := dev.Open(usb.WithAutoDetachKernelDriver())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })
	if err := h.ClaimInterface(context.Background(), ifaceNum); err != nil {
		t.Fatalf("ClaimInterface(%d): %v", ifaceNum, err)
	}

	size := int(ep.MaxPacketSize)
	if size == 0 {
		size = 8
	}
	tr, err := h.SubmitInterrupt(int(ep.EndpointAddress), endpointDir(ep), make([]byte, size))
	if err != nil {
		t.Fatalf("SubmitInterrupt: %v", err)
	}
	if err := tr.Cancel(); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	select {
	case <-tr.Done():
		if s := tr.Status(); s != usb.TransferCancelled {
			t.Errorf("status after Cancel = %s, want cancelled", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cancelled completion")
	}
}

// makeCBW builds a Bulk-Only Transport Command Block Wrapper carrying a SCSI
// command block.
func makeCBW(tag, dataLen uint32, dataIn bool, cb []byte) []byte {
	b := make([]byte, 31)
	binary.LittleEndian.PutUint32(b[0:], 0x43425355) // dCBWSignature "USBC"
	binary.LittleEndian.PutUint32(b[4:], tag)        // dCBWTag
	binary.LittleEndian.PutUint32(b[8:], dataLen)    // dCBWDataTransferLength
	if dataIn {
		b[12] = 0x80 // bmCBWFlags: data-in
	}
	b[13] = 0             // bCBWLUN
	b[14] = byte(len(cb)) // bCBWCBLength
	copy(b[15:], cb)
	return b
}

// resetBulkOnly runs a Bulk-Only Transport reset recovery, since detaching the
// kernel's driver can interrupt a command it was running.
func resetBulkOnly(t *testing.T, h *usb.DeviceHandle, iface, in, out int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := h.ControlTransfer(ctx, 0x21, 0xff, 0, uint16(iface), nil); err != nil {
		t.Fatalf("Bulk-Only reset: %v", err)
	}
	for _, ep := range []int{in, out} {
		if err := h.ClearHalt(ctx, ep); err != nil {
			t.Fatalf("ClearHalt(%#x): %v", ep, err)
		}
	}
}

// TestBulkRoundTrip drives a real bulk IN and OUT round trip against an emulated
// mass-storage device by running a SCSI INQUIRY over Bulk-Only Transport, both
// synchronously and asynchronously.
func TestBulkRoundTrip(t *testing.T) {
	dev := requireDevice(t, "mass-storage device", func(d *usb.Device) bool {
		return openable(d) && hasInterfaceClass(d, classMassStorage)
	})
	ifaceNum, _, epOut, ok := interfaceWithEndpoint(dev, classMassStorage, xferBulk, usb.DirectionOut)
	if !ok {
		t.Skip("mass-storage interface has no bulk-OUT endpoint")
	}
	_, _, epIn, ok := interfaceWithEndpoint(dev, classMassStorage, xferBulk, usb.DirectionIn)
	if !ok {
		t.Skip("mass-storage interface has no bulk-IN endpoint")
	}

	h, err := dev.Open(usb.WithAutoDetachKernelDriver())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })
	if err := h.ClaimInterface(context.Background(), ifaceNum); err != nil {
		t.Fatalf("ClaimInterface(%d): %v", ifaceNum, err)
	}

	resetBulkOnly(t, h, ifaceNum, int(epIn.EndpointAddress), int(epOut.EndpointAddress))

	for _, async := range []bool{false, true} {
		mode := "sync"
		if async {
			mode = "async"
		}
		t.Run(mode, func(t *testing.T) {
			inquiry(t, h, epOut.EndpointAddress, epIn.EndpointAddress, async)
		})
	}

	// With WithShortNotOK the kernel fails the 13-byte CSW read into a larger
	// buffer with -EREMOTEIO, still reporting the bytes received.
	t.Run("short-not-ok", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		cbw := makeCBW(0x5a5a5a5a, 0, false, []byte{0x00, 0, 0, 0, 0, 0}) // TEST UNIT READY
		if _, err := h.BulkTransfer(ctx, int(epOut.EndpointAddress), usb.DirectionOut, cbw); err != nil {
			t.Fatalf("write CBW: %v", err)
		}
		tr, err := h.SubmitBulk(int(epIn.EndpointAddress), usb.DirectionIn, make([]byte, 512), usb.WithShortNotOK())
		if err != nil {
			t.Fatal(err)
		}
		n, err := tr.Wait(ctx)
		if n != 13 || !errors.Is(err, usb.ErrShortTransfer) || tr.Status() != usb.TransferShort {
			t.Errorf("CSW read = (%d, %v) status %v, want (13, ErrShortTransfer) short", n, err, tr.Status())
		}
	})
}

// inquiry runs one SCSI INQUIRY, all three BOT phases, and validates the CSW.
func inquiry(t *testing.T, h *usb.DeviceHandle, epOut, epIn byte, async bool) {
	t.Helper()
	xfer := func(epAddr byte, dir usb.Direction, buf []byte) (int, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if async {
			tr, err := h.SubmitBulk(int(epAddr), dir, buf)
			if err != nil {
				return 0, err
			}
			return tr.Wait(ctx)
		}
		return h.BulkTransfer(ctx, int(epAddr), dir, buf)
	}

	const inquiryLen = 36
	cbw := makeCBW(0x9a9a9a9a, inquiryLen, true, []byte{0x12, 0x00, 0x00, 0x00, inquiryLen, 0x00})
	if n, err := xfer(epOut, usb.DirectionOut, cbw); err != nil || n != len(cbw) {
		t.Fatalf("write CBW: n=%d err=%v", n, err)
	}

	data := make([]byte, inquiryLen)
	if _, err := xfer(epIn, usb.DirectionIn, data); err != nil {
		t.Fatalf("read INQUIRY data: %v", err)
	}
	// The peripheral device type is the low 5 bits of byte 0; 0x00 is a direct
	// access block device, which is what usb-storage presents.
	t.Logf("INQUIRY peripheral type=%#02x vendor=%q", data[0]&0x1f, strings.TrimSpace(string(data[8:16])))

	csw := make([]byte, 13)
	if n, err := xfer(epIn, usb.DirectionIn, csw); err != nil || n < 13 {
		t.Fatalf("read CSW: n=%d err=%v", n, err)
	}
	if sig := binary.LittleEndian.Uint32(csw); sig != 0x53425355 { // "USBS"
		t.Errorf("CSW signature = %#08x, want 0x53425355 (USBS)", sig)
	}
	if csw[12] != 0 {
		t.Errorf("CSW bCSWStatus = %d, want 0 (passed)", csw[12])
	}
}

// TestClearHaltAndReset exercises ClearHalt and ResetEndpoint on a claimed bulk
// endpoint. Provoking a deterministic stall depends on device behavior, so this
// verifies the ioctl plumbing itself.
func TestClearHaltAndReset(t *testing.T) {
	dev := requireDevice(t, "mass-storage device", func(d *usb.Device) bool {
		return openable(d) && hasInterfaceClass(d, classMassStorage)
	})
	ifaceNum, _, epIn, ok := interfaceWithEndpoint(dev, classMassStorage, xferBulk, usb.DirectionIn)
	if !ok {
		t.Skip("mass-storage interface has no bulk-IN endpoint")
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

	if err := h.ClearHalt(ctx, int(epIn.EndpointAddress)); err != nil {
		t.Errorf("ClearHalt(%#02x): %v", epIn.EndpointAddress, err)
	}
	if err := h.ResetEndpoint(ctx, int(epIn.EndpointAddress)); err != nil {
		t.Errorf("ResetEndpoint(%#02x): %v", epIn.EndpointAddress, err)
	}
}

// TestSyncInterruptDeadlineAndClose drives the synchronous path on a real HID
// interrupt endpoint. InterruptTransfer submits a bulk URB, which the kernel
// turns into an interrupt URB. On an idle keyboard a deadline must end the read
// cleanly, and Close must end a read blocked with no deadline at all.
func TestSyncInterruptDeadlineAndClose(t *testing.T) {
	dev := requireDevice(t, "HID device", func(d *usb.Device) bool {
		return openable(d) && hasInterfaceClass(d, classHID)
	})
	ifaceNum, _, ep, ok := interfaceWithEndpoint(dev, classHID, xferInterrupt, usb.DirectionIn)
	if !ok {
		t.Skip("HID device has no interrupt-IN endpoint")
	}
	h, err := dev.Open(usb.WithAutoDetachKernelDriver())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })
	if err := h.ClaimInterface(context.Background(), ifaceNum); err != nil {
		t.Fatalf("ClaimInterface(%d): %v", ifaceNum, err)
	}
	size := max(int(ep.MaxPacketSize), 8)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	n, err := h.InterruptTransfer(ctx, int(ep.EndpointAddress), endpointDir(ep), make([]byte, size))
	cancel()
	switch {
	case err == nil:
		t.Logf("sync interrupt read returned %d bytes", n)
	case errors.Is(err, context.DeadlineExceeded):
		t.Log("sync interrupt read idle: clean deadline")
	default:
		t.Fatalf("sync interrupt read failed: %v", err)
	}

	errc := make(chan error, 1)
	go func() {
		_, err := h.InterruptTransfer(context.Background(), int(ep.EndpointAddress), endpointDir(ep), make([]byte, size))
		errc <- err
	}()
	time.Sleep(100 * time.Millisecond) // let the read block on the idle endpoint
	if err := h.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case err := <-errc:
		if !errors.Is(err, usb.ErrHandleClosed) {
			t.Errorf("blocked sync read ended by Close = %v, want ErrHandleClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not end a sync read blocked with no deadline")
	}
}
