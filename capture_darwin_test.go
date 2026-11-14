package usb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"
)

// Without root or the entitlement, IOKit reports a capture as done while
// doing nothing, so the handle must refuse before asking.
func TestCaptureNotAllowed(t *testing.T) {
	fakeCapture(t, false)
	f := newFakeDevice()
	h := openFake(t, f)
	ctx := context.Background()
	if err := h.DetachKernelDriver(ctx, 0); !errors.Is(err, ErrAccess) {
		t.Errorf("DetachKernelDriver = %v, want ErrAccess", err)
	}
	if err := h.DetachKernelDriverAndClaimInterface(ctx, 0); !errors.Is(err, ErrAccess) {
		t.Errorf("DetachKernelDriverAndClaimInterface = %v, want ErrAccess", err)
	}
	if slices.ContainsFunc(f.callLog(), func(c string) bool { return c == "reenumerate capture" }) {
		t.Error("asked IOKit to capture without permission")
	}
}

// DetachKernelDriver captures the whole device: claimed interfaces are
// released, with their transfers cancelled, and claimed again on the
// returned device. Close releases the capture before closing the device.
func TestDetachKernelDriverCaptures(t *testing.T) {
	waited := fakeCapture(t, true)
	f := newFakeDevice()
	f.owners[0] = "AppleUserUSBHostHIDDevice"
	h := openFake(t, f)
	ctx := context.Background()
	if err := h.ClaimInterface(ctx, 1); err != nil {
		t.Fatal(err)
	}
	tr, err := h.SubmitInterrupt(0x83, DirectionIn, make([]byte, 4))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.DetachKernelDriver(ctx, 0); err != nil {
		t.Fatal(err)
	}
	requireDone(t, tr, TransferCancelled)
	if len(*waited) != 0 {
		t.Errorf("a capture waited for re-enumeration of entries %v; the device object survives it", *waited)
	}
	if owner, _ := f.InterfaceOwner(0); owner != "" {
		t.Errorf("interface 0 still owned by %q", owner)
	}
	// The reclaimed interface works on the new device object.
	tr, err = h.SubmitInterrupt(0x83, DirectionIn, make([]byte, 4))
	if err != nil {
		t.Fatal(err)
	}
	f.iface(1).complete(0x83, []byte{1})
	if n, err := tr.Wait(ctx); n != 1 || err != nil {
		t.Errorf("transfer after capture = %d, %v", n, err)
	}
	if err := h.DetachKernelDriver(ctx, 1); err != nil { // already captured
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	// Close waits for the released device to come back.
	if !slices.Equal(*waited, []uint64{1}) {
		t.Errorf("Close waited for entries %v, want [1]", *waited)
	}
	want := []string{
		"open iface 1", "abort 1 0x83", "close iface 1", "reenumerate capture", "close", "open iface 1",
		"close iface 1", "reenumerate release", "close",
	}
	if got := f.callLog(); !slices.Equal(got, want) {
		t.Errorf("calls = %q\nwant %q", got, want)
	}
}

// AttachKernelDriver returns a captured device to its drivers, which claim
// its interfaces again, so the handle's claims end.
func TestAttachKernelDriverReleases(t *testing.T) {
	waited := fakeCapture(t, true)
	f := newFakeDevice()
	f.owners[0] = "AppleUserUSBHostHIDDevice"
	h := openFake(t, f)
	ctx := context.Background()
	if err := h.AttachKernelDriver(ctx, 0); err != nil { // not captured: nothing to do
		t.Fatal(err)
	}
	if err := h.DetachKernelDriverAndClaimInterface(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if err := h.AttachKernelDriver(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if owner, _ := f.InterfaceOwner(0); owner != "AppleUserUSBHostHIDDevice" {
		t.Errorf("interface 0 owner = %q after release", owner)
	}
	// A release replaces the device object; the handle waits for the new one.
	if !slices.Equal(*waited, []uint64{1}) || f.EntryID() != 2 {
		t.Errorf("waited for entries %v, device entry now %d", *waited, f.EntryID())
	}
	if _, err := h.SubmitBulk(0x81, DirectionIn, make([]byte, 4)); err == nil {
		t.Error("the claim survived AttachKernelDriver")
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"reenumerate capture", "close", "open iface 0",
		"close iface 0", "reenumerate release", "close", // AttachKernelDriver
		"close", // Close: nothing captured any more
	}
	if got := f.callLog(); !slices.Equal(got, want) {
		t.Errorf("calls = %q\nwant %q", got, want)
	}
}

// WithAutoDetachKernelDriver captures the device when ClaimInterface finds a
// driver bound, and only then.
func TestAutoDetachKernelDriver(t *testing.T) {
	for _, tc := range []struct {
		owner   string
		capture bool
	}{
		{"AppleUserUSBHostHIDDevice", true},
		{"pid 386, usbaudiod", true},
		{"", false},
		{fmt.Sprintf("pid %d, usb.test", os.Getpid()), false},
	} {
		t.Run(tc.owner, func(t *testing.T) {
			fakeCapture(t, true)
			f := newFakeDevice()
			f.owners[0] = tc.owner
			h := openFake(t, f, WithAutoDetachKernelDriver())
			if err := h.ClaimInterface(context.Background(), 0); err != nil {
				t.Fatal(err)
			}
			if got := slices.Contains(f.callLog(), "reenumerate capture"); got != tc.capture {
				t.Errorf("captured = %v, want %v", got, tc.capture)
			}
			if _, err := h.SubmitBulk(0x81, DirectionIn, make([]byte, 4)); err != nil {
				t.Errorf("interface not claimed: %v", err)
			}
		})
	}

	// Without the option a bound driver is left alone.
	fakeCapture(t, true)
	f := newFakeDevice()
	f.owners[0] = "AppleUserUSBHostHIDDevice"
	h := openFake(t, f)
	if err := h.ClaimInterface(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(f.callLog(), "reenumerate capture") {
		t.Error("captured without WithAutoDetachKernelDriver")
	}
}

// When the device cannot be reopened after a capture, or does not come back
// after a release, the handle closes.
func TestCaptureDeviceGone(t *testing.T) {
	ctx := context.Background()
	fakeCapture(t, true)
	f := newFakeDevice()
	h := openFake(t, f)
	openDevice = func(uint32) (ioDevice, error) { return nil, ErrNoDevice }
	if err := h.DetachKernelDriver(ctx, 0); !errors.Is(err, ErrNoDevice) {
		t.Errorf("DetachKernelDriver = %v, want ErrNoDevice", err)
	}
	if err := h.ClaimInterface(ctx, 0); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("ClaimInterface after the device was lost = %v, want ErrHandleClosed", err)
	}
	if err := h.Close(); err != nil {
		t.Errorf("Close = %v", err)
	}

	f = newFakeDevice()
	h = openFake(t, f)
	if err := h.DetachKernelDriver(ctx, 0); err != nil {
		t.Fatal(err)
	}
	awaitReEnumerated = func(uint32, uint64, time.Duration) error { return ErrTimeout }
	if err := h.AttachKernelDriver(ctx, 0); !errors.Is(err, ErrTimeout) {
		t.Errorf("AttachKernelDriver = %v, want ErrTimeout", err)
	}
	if err := h.ClaimInterface(ctx, 0); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("ClaimInterface after the device was lost = %v, want ErrHandleClosed", err)
	}
}

// macOS leaves mass-storage drivers bound through a capture, so detaching one
// fails, but the device stays captured until Close releases it.
func TestCaptureKeepsMassStorageDriver(t *testing.T) {
	fakeCapture(t, true)
	f := newFakeDevice()
	f.owners[0] = "IOUSBMassStorageInterfaceNub"
	f.owners[1] = "AppleUserUSBHostHIDDevice"
	f.keepOwners = map[int]bool{0: true}
	h := openFake(t, f)
	ctx := context.Background()
	if err := h.DetachKernelDriver(ctx, 0); !errors.Is(err, ErrBusy) {
		t.Errorf("DetachKernelDriver(mass storage) = %v, want ErrBusy", err)
	}
	if err := h.DetachKernelDriverAndClaimInterface(ctx, 1); err != nil {
		t.Errorf("the HID interface was not freed: %v", err)
	}
	captures := 0
	for _, c := range f.callLog() {
		if c == "reenumerate capture" {
			captures++
		}
	}
	if captures != 1 {
		t.Errorf("captured %d times, want once", captures)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(f.callLog(), "reenumerate release") {
		t.Error("Close did not release the capture")
	}
}

func TestDetachKernelDriverErrors(t *testing.T) {
	fakeCapture(t, true)
	f := newFakeDevice()
	h := openFake(t, f)
	if err := h.DetachKernelDriver(context.Background(), 9); err == nil {
		t.Error("DetachKernelDriver of a missing interface succeeded")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.DetachKernelDriver(ctx, 0); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled ctx: %v", err)
	}
	if len(f.callLog()) != 0 {
		t.Errorf("calls = %q", f.callLog())
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	for name, op := range map[string]func() error{
		"DetachKernelDriver":                  func() error { return h.DetachKernelDriver(context.Background(), 0) },
		"AttachKernelDriver":                  func() error { return h.AttachKernelDriver(context.Background(), 0) },
		"DetachKernelDriverAndClaimInterface": func() error { return h.DetachKernelDriverAndClaimInterface(context.Background(), 0) },
	} {
		if err := op(); !errors.Is(err, ErrHandleClosed) {
			t.Errorf("%s after Close = %v", name, err)
		}
	}
}
