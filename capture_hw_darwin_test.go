//go:build darwin && usbhw

package usb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"samuelks.com/usb/internal/iokit"
)

// captureDevice finds the device the environment variable env names
// ("vvvv:pppp", hex). Capturing takes the device from macOS for the test's
// duration, so these tests run only on a device named explicitly, and only
// as root.
func captureDevice(t *testing.T, env string) *Device {
	t.Helper()
	spec := os.Getenv(env)
	if spec == "" {
		t.Skipf("set %s=vvvv:pppp to name a device the test may capture", env)
	}
	if !iokit.CaptureAllowed() {
		t.Skip("capturing needs root")
	}
	vs, ps, _ := strings.Cut(spec, ":")
	vid, err1 := strconv.ParseUint(vs, 16, 16)
	pid, err2 := strconv.ParseUint(ps, 16, 16)
	if err1 != nil || err2 != nil {
		t.Fatalf("bad %s %q", env, spec)
	}
	roots, err := NewContext().EnumerateDevices(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range allDevices(roots) {
		if d.VendorID == uint16(vid) && d.ProductID == uint16(pid) {
			return d
		}
	}
	t.Fatalf("no device %s", spec)
	return nil
}

// captureTarget finds the device USB_CAPTURE_DEVICE names and an interface
// of it with an interrupt IN endpoint and a driver.
func captureTarget(t *testing.T) (*Device, *Interface, uint8) {
	t.Helper()
	d := captureDevice(t, "USB_CAPTURE_DEVICE")
	for _, in := range d.Interfaces {
		for _, ep := range in.Endpoints {
			if ep.Address&0x80 != 0 && ep.Attributes&0x03 == 0x03 && in.Driver != "" {
				return d, in, ep.Address
			}
		}
	}
	t.Fatalf("%04x:%04x has no driver-owned interface with an interrupt IN endpoint", d.VendorID, d.ProductID)
	return nil, nil, 0
}

// awaitOwner polls KernelDriver until it returns want.
func awaitOwner(t *testing.T, h *DeviceHandle, iface int, want func(string) bool) string {
	t.Helper()
	var owner string
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		owner, _ = h.KernelDriver(context.Background(), iface)
		if want(owner) {
			return owner
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("interface %d owner is %q", iface, owner)
	return owner
}

// TestCaptureHID captures a HID device from its driver, reads its interrupt
// endpoint, returns it with AttachKernelDriver and checks the system driver
// rebinds; then captures it again and checks Close returns it too.
func TestCaptureHID(t *testing.T) {
	d, in, ep := captureTarget(t)
	ctx := context.Background()
	driver := in.Driver
	t.Logf("capturing %04x:%04x interface %d from %q", d.VendorID, d.ProductID, in.Number, driver)

	h, err := d.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close() //nolint:errcheck // test cleanup; Close is checked below
	start := time.Now()
	if err := h.DetachKernelDriverAndClaimInterface(ctx, in.Number); err != nil {
		t.Fatal(err)
	}
	t.Logf("captured and claimed in %v", time.Since(start))
	mine := fmt.Sprintf("pid %d,", os.Getpid())
	if owner, _ := h.KernelDriver(ctx, in.Number); !strings.HasPrefix(owner, mine) {
		t.Errorf("owner after capture = %q, want this process", owner)
	}

	rctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	n, err := h.InterruptTransfer(rctx, int(ep), DirectionIn, make([]byte, 64))
	cancel()
	switch {
	case err == nil:
		t.Logf("interrupt read: %d bytes", n)
	case errors.Is(err, context.DeadlineExceeded):
		t.Log("interrupt read: no input report within 500ms (the endpoint is live)")
	default:
		t.Errorf("interrupt read: %v", err)
	}

	start = time.Now()
	if err := h.AttachKernelDriver(ctx, in.Number); err != nil {
		t.Fatal(err)
	}
	owner := awaitOwner(t, h, in.Number, func(o string) bool { return o == driver })
	t.Logf("released in %v; %q rebound", time.Since(start), owner)

	// Close returns a captured device as well.
	if err := h.DetachKernelDriver(ctx, in.Number); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	h2, err := d.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer h2.Close() //nolint:errcheck // test cleanup
	awaitOwner(t, h2, in.Number, func(o string) bool { return o == driver })
}

// Without root or the entitlement, capture is refused rather than silently
// doing nothing.
func TestCaptureRefusedWithoutPrivilege(t *testing.T) {
	if iokit.CaptureAllowed() {
		t.Skip("running with capture privilege")
	}
	roots, err := NewContext().EnumerateDevices(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range allDevices(roots) {
		if d.DevPath == "" || len(d.Interfaces) == 0 {
			continue
		}
		h, err := d.Open()
		if err != nil {
			continue
		}
		defer h.Close() //nolint:errcheck // test cleanup
		if err := h.DetachKernelDriver(context.Background(), d.Interfaces[0].Number); !errors.Is(err, ErrAccess) {
			t.Errorf("DetachKernelDriver = %v, want ErrAccess", err)
		}
		return
	}
	t.Skip("no device")
}
