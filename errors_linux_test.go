package usb

import (
	"context"
	"errors"
	"testing"

	"golang.org/x/sys/unix"
	"samuelks.com/usb/internal/usbfs"
)

// Close after an unplug succeeds: the release and reattach fail only because
// the device is gone.
func TestCloseAfterUnplug(t *testing.T) {
	fake := &fakeDevice{
		releaseErr: map[int]error{0: usbfs.Errno(unix.ENODEV)},
		attachErr:  map[int]error{1: usbfs.Errno(unix.ESHUTDOWN)},
	}
	h := newTestHandle(fake, false)
	ctx := context.Background()
	if err := h.ClaimInterface(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if err := h.DetachKernelDriver(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Errorf("Close after unplug = %v, want nil", err)
	}
}

// A transfer reports TransferPending until it completes.
func TestTransferPendingStatus(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	tr, err := h.SubmitBulk(1, DirectionIn, make([]byte, 8))
	if err != nil {
		t.Fatal(err)
	}
	if got := tr.Status(); got != TransferPending {
		t.Errorf("Status before completion = %v, want pending", got)
	}
	fake.complete(tr.urb, 0, 8)
	<-tr.Done()
	if got := tr.Status(); got != TransferCompleted {
		t.Errorf("Status after completion = %v, want completed", got)
	}
}

// A transfer the caller cancels reports context.Canceled, and a failed
// submit's errno maps to its sentinel.
func TestTransferErrorSentinels(t *testing.T) {
	fake := &fakeDevice{discardCompletes: true}
	h := newTestHandle(fake, false)
	tr, err := h.SubmitBulk(1, DirectionIn, make([]byte, 8))
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.Cancel(); err != nil {
		t.Fatal(err)
	}
	<-tr.Done()
	if _, err := tr.Result(); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled transfer = %v, want context.Canceled", err)
	}

	fake.submitErr = usbfs.Errno(unix.ENODEV)
	if _, err := h.SubmitBulk(1, DirectionIn, make([]byte, 8)); !errors.Is(err, ErrNoDevice) {
		t.Errorf("submit to an unplugged device = %v, want ErrNoDevice", err)
	}
}

// WithShortNotOK sets the URB flag, and the kernel's -EREMOTEIO for a short
// read completes the transfer with ErrShortTransfer and the bytes received.
func TestSubmitShortNotOK(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	tr, err := h.SubmitBulk(1, DirectionIn, make([]byte, 64), WithShortNotOK())
	if err != nil {
		t.Fatal(err)
	}
	if tr.urb.Flags&usbfs.URBShortNotOK == 0 {
		t.Error("URBShortNotOK not set on the submitted URB")
	}
	fake.complete(tr.urb, -int32(unix.EREMOTEIO), 13)
	<-tr.Done()
	n, err := tr.Result()
	if n != 13 || tr.Status() != TransferShort || !errors.Is(err, ErrShortTransfer) {
		t.Errorf("Result = (%d, %v) status %v, want (13, ErrShortTransfer) short", n, err, tr.Status())
	}

	plain, err := h.SubmitInterrupt(1, DirectionIn, make([]byte, 8))
	if err != nil {
		t.Fatal(err)
	}
	if plain.urb.Flags != 0 {
		t.Errorf("URB flags = %#x without options, want 0", plain.urb.Flags)
	}
}
