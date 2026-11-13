//go:build linux && usbhw

package usbfs

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"testing"
	"time"
	"unsafe"
)

// These tests require a real, accessible USB device. Point USB_TEST_DEV at a
// device node the process can read and write:
//
//	USB_TEST_DEV=/dev/bus/usb/001/005 go test -tags usbhw ./internal/usbfs/
//
// When USB_TEST_DEV is unset, as under qemu-test, they scan /dev/bus/usb instead,
// preferring a non-root-hub node so the claim and transfer tests target a real
// attached device.
func testDevicePath(t *testing.T) string {
	t.Helper()
	if path := os.Getenv("USB_TEST_DEV"); path != "" {
		return path
	}
	nodes, _ := filepath.Glob("/dev/bus/usb/*/*")
	sort.Strings(nodes)
	for _, n := range nodes {
		if filepath.Base(n) != "001" {
			return n
		}
	}
	t.Skip("set USB_TEST_DEV=/dev/bus/usb/BBB/DDD or attach a USB peripheral to run hardware tests")
	return ""
}

func TestOpenAndQuery(t *testing.T) {
	d, err := OpenDevice(testDevicePath(t))
	if err != nil {
		t.Fatalf("OpenDevice: %v", err)
	}
	//nolint:errcheck
	defer d.Close()

	ctx := context.Background()
	if _, err := d.Capabilities(ctx); err != nil {
		t.Errorf("Capabilities: %v", err)
	}
	if _, err := d.Speed(ctx); err != nil {
		t.Errorf("Speed: %v", err)
	}
	if _, err := d.ActiveConfig(ctx); err != nil {
		t.Errorf("ActiveConfig: %v", err)
	}
	// ConnectInfo is read-only and safe on any device, and the device number is
	// always non-zero for an attached peripheral.
	if devNum, _, err := d.ConnectInfo(ctx); err != nil {
		t.Errorf("ConnectInfo: %v", err)
	} else if devNum == 0 {
		t.Errorf("ConnectInfo devnum = 0, want non-zero")
	}
}

func TestClaimReleaseRoundTrip(t *testing.T) {
	d, err := OpenDevice(testDevicePath(t))
	if err != nil {
		t.Fatalf("OpenDevice: %v", err)
	}
	//nolint:errcheck
	defer d.Close()

	ctx := context.Background()
	if err := d.DetachKernelDriverAndClaimInterface(ctx, 0); err != nil {
		t.Fatalf("DetachKernelDriverAndClaimInterface(0): %v", err)
	}
	if err := d.ReleaseInterface(ctx, 0); err != nil {
		t.Errorf("ReleaseInterface(0): %v", err)
	}
	if err := d.AttachKernelDriver(ctx, 0); err != nil {
		t.Errorf("AttachKernelDriver(0): %v", err)
	}
}

// TestAsyncControlURB exercises the real submit and reap path on any device by
// submitting an async control GET_DESCRIPTOR URB, which needs no interface claim,
// and waiting for the poller to reap it.
func TestAsyncControlURB(t *testing.T) {
	d, err := OpenDevice(testDevicePath(t))
	if err != nil {
		t.Fatalf("OpenDevice: %v", err)
	}
	//nolint:errcheck
	defer d.Close()

	done := make(chan *URB, 1)
	if err := d.StartAsync(func(u *URB) { done <- u }); err != nil {
		t.Fatalf("StartAsync: %v", err)
	}

	// An 8-byte setup packet followed by the 18-byte buffer the device fills in.
	buf := make([]byte, 8+18)
	buf[0] = 0x80 // bmRequestType: device-to-host, standard, device
	buf[1] = 0x06 // bRequest: GET_DESCRIPTOR
	buf[3] = 0x01 // wValue high: DEVICE descriptor type
	buf[6] = 18   // wLength low
	u := &URB{
		Type:         URBTypeControl,
		Endpoint:     0,
		Buffer:       uintptr(unsafe.Pointer(&buf[0])),
		BufferLength: int32(len(buf)),
	}
	if err := d.SubmitURB(u); err != nil {
		t.Fatalf("SubmitURB: %v", err)
	}
	select {
	case ru := <-done:
		if ru != u {
			t.Fatalf("reaped a different URB than submitted")
		}
		if ru.Status != 0 {
			t.Fatalf("URB status = %d, want 0", ru.Status)
		}
		if ru.ActualLength < 18 {
			t.Fatalf("ActualLength = %d, want >= 18", ru.ActualLength)
		}
		runtime.KeepAlive(buf)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for URB completion")
	}
}
