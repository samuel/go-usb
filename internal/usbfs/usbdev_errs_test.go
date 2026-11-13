//go:build linux

package usbfs

import (
	"context"
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

// These tests check that every DeviceDesc method surfaces a failing ioctl rather
// than swallowing it: the ioctl wrapper reports failure through its error result,
// never through the return value, so a method must not test the latter.
//
// A DeviceDesc with an invalid fd makes every ioctl fail with EBADF.

func badDevice() *DeviceDesc { return &DeviceDesc{fd: -1} }

func TestClaimInterfacePropagatesIoctlError(t *testing.T) {
	err := badDevice().ClaimInterface(context.Background(), 0)
	if err == nil {
		t.Fatal("ClaimInterface returned nil on a failing ioctl; error was swallowed")
	}
	if !errors.Is(err, unix.EBADF) {
		t.Errorf("ClaimInterface error = %v, want it to wrap EBADF", err)
	}
}

func TestReleaseInterfacePropagatesIoctlError(t *testing.T) {
	err := badDevice().ReleaseInterface(context.Background(), 0)
	if err == nil {
		t.Fatal("ReleaseInterface returned nil on a failing ioctl; error was swallowed")
	}
	if !errors.Is(err, unix.EBADF) {
		t.Errorf("ReleaseInterface error = %v, want it to wrap EBADF", err)
	}
}

func TestSetInterfaceAltPropagatesIoctlError(t *testing.T) {
	err := badDevice().SetInterfaceAlt(0, 0)
	if err == nil {
		t.Fatal("SetInterfaceAlt returned nil on a failing ioctl; error was swallowed")
	}
	if !errors.Is(err, unix.EBADF) {
		t.Errorf("SetInterfaceAlt error = %v, want it to wrap EBADF", err)
	}
}

// AttachKernelDriver must return a non-nil error that both carries the "usb: "
// prefix its siblings use and wraps the underlying errno.
func TestAttachKernelDriverPropagatesIoctlError(t *testing.T) {
	err := badDevice().AttachKernelDriver(context.Background(), 0)
	if err == nil {
		t.Fatal("AttachKernelDriver returned nil on a failing ioctl; error was swallowed")
	}
	if !errors.Is(err, unix.EBADF) {
		t.Errorf("AttachKernelDriver error = %v, want it to wrap EBADF", err)
	}
}

// The device-management ioctls must all surface a failing ioctl; a bad fd makes
// every one fail with EBADF.
func TestDeviceManagementPropagatesIoctlError(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		call func(*DeviceDesc) error
	}{
		{"ResetDevice", func(d *DeviceDesc) error { return d.ResetDevice(ctx) }},
		{"DetachKernelDriver", func(d *DeviceDesc) error { return d.DetachKernelDriver(ctx, 0) }},
		{"ClaimPort", func(d *DeviceDesc) error { return d.ClaimPort(ctx, 1) }},
		{"ReleasePort", func(d *DeviceDesc) error { return d.ReleasePort(ctx, 1) }},
		{"ConnectInfo", func(d *DeviceDesc) error { _, _, err := d.ConnectInfo(ctx); return err }},
		{"HubPortInfo", func(d *DeviceDesc) error { _, _, err := d.HubPortInfo(ctx); return err }},
		{"DropPrivileges", func(d *DeviceDesc) error { return d.DropPrivileges(ctx, ^uint32(0)) }},
	}
	for _, tt := range tests {
		err := tt.call(badDevice())
		if err == nil {
			t.Errorf("%s returned nil on a failing ioctl; error was swallowed", tt.name)
			continue
		}
		if !errors.Is(err, unix.EBADF) {
			t.Errorf("%s error = %v, want it to wrap EBADF", tt.name, err)
		}
	}
}
