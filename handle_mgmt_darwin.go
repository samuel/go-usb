package usb

import (
	"context"
	"fmt"

	"samuelks.com/usb/internal/iokit"
)

// IOKit kUSBDeviceSpeed* values.
const (
	iokitSpeedLow          = 0
	iokitSpeedFull         = 1
	iokitSpeedHigh         = 2
	iokitSpeedSuper        = 3
	iokitSpeedSuperPlus    = 4
	iokitSpeedSuperPlusBy2 = 5
)

// speedFromIOKit maps a kUSBDeviceSpeed* value to a Speed.
func speedFromIOKit(s uint8) Speed {
	switch s {
	case iokitSpeedLow:
		return SpeedLow
	case iokitSpeedFull:
		return SpeedFull
	case iokitSpeedHigh:
		return SpeedHigh
	case iokitSpeedSuper:
		return SpeedSuper
	case iokitSpeedSuperPlus, iokitSpeedSuperPlusBy2:
		return SpeedSuperPlus
	default:
		return SpeedUnknown
	}
}

// device runs fn with the open device under h.mu.
func (h *DeviceHandle) device(ctx context.Context, fn func(*iokit.Device) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	return fn(h.idev)
}

// Speed returns the negotiated bus speed of the device.
func (h *DeviceHandle) Speed(ctx context.Context) (Speed, error) {
	speed := SpeedUnknown
	err := h.device(ctx, func(d *iokit.Device) error {
		s, err := d.Speed()
		speed = speedFromIOKit(s)
		return err
	})
	return speed, err
}

// ConnectInfo reports the device's address on its bus and whether it is
// operating at low speed.
func (h *DeviceHandle) ConnectInfo(ctx context.Context) (ConnectInfo, error) {
	var info ConnectInfo
	err := h.device(ctx, func(d *iokit.Device) error {
		addr, err := d.Address()
		if err != nil {
			return err
		}
		s, err := d.Speed()
		if err != nil {
			return err
		}
		info = ConnectInfo{DevNum: uint32(addr), LowSpeed: s == iokitSpeedLow}
		return nil
	})
	return info, err
}

// KernelDriver returns the client holding an interface open, or "" if none
// does: a driver's name, such as "AppleUserUSBHostHIDDevice", or "pid N, name"
// for a user process, including this one once it has claimed the interface.
func (h *DeviceHandle) KernelDriver(ctx context.Context, ifaceNum int) (string, error) {
	var owner string
	err := h.device(ctx, func(d *iokit.Device) error {
		var err error
		owner, err = d.InterfaceOwner(ifaceNum)
		return err
	})
	return owner, err
}

// Capabilities returns the Cap* bits that hold on macOS: only
// CapNoPacketSizeLim, since IOKit accepts a transfer of any length. The other
// bits describe usbfs features and are never set.
func (h *DeviceHandle) Capabilities(ctx context.Context) (uint32, error) {
	return CapNoPacketSizeLim, h.device(ctx, func(*iokit.Device) error { return nil })
}

// unsupported returns the error for an operation IOKit has no equivalent for.
func unsupported(op string) error {
	return fmt.Errorf("usb: %s: %w", op, ErrUnsupported)
}

// DetachKernelDriver is not supported on macOS; it returns an error wrapping
// ErrUnsupported.
func (h *DeviceHandle) DetachKernelDriver(context.Context, int) error {
	return unsupported("DetachKernelDriver")
}

// AttachKernelDriver is not supported on macOS; it returns an error wrapping
// ErrUnsupported.
func (h *DeviceHandle) AttachKernelDriver(context.Context, int) error {
	return unsupported("AttachKernelDriver")
}

// DetachKernelDriverAndClaimInterface is not supported on macOS; it returns an
// error wrapping ErrUnsupported.
func (h *DeviceHandle) DetachKernelDriverAndClaimInterface(context.Context, int) error {
	return unsupported("DetachKernelDriverAndClaimInterface")
}

// ClaimPort is not supported on macOS; it returns an error wrapping
// ErrUnsupported.
func (h *DeviceHandle) ClaimPort(context.Context, int) error {
	return unsupported("ClaimPort")
}

// ReleasePort is not supported on macOS; it returns an error wrapping
// ErrUnsupported.
func (h *DeviceHandle) ReleasePort(context.Context, int) error {
	return unsupported("ReleasePort")
}

// HubPortInfo is not supported on macOS; it returns an error wrapping
// ErrUnsupported.
func (h *DeviceHandle) HubPortInfo(context.Context) (HubPortInfo, error) {
	return HubPortInfo{}, unsupported("HubPortInfo")
}

// DropPrivileges is not supported on macOS; it returns an error wrapping
// ErrUnsupported.
func (h *DeviceHandle) DropPrivileges(context.Context, uint32) error {
	return unsupported("DropPrivileges")
}

// AllocDMABuffer is not supported on macOS; it returns an error wrapping
// ErrUnsupported. Use an ordinary make([]byte, length) instead.
func (h *DeviceHandle) AllocDMABuffer(int) ([]byte, error) {
	return nil, unsupported("AllocDMABuffer")
}

// FreeDMABuffer is not supported on macOS; it returns an error wrapping
// ErrUnsupported.
func (h *DeviceHandle) FreeDMABuffer([]byte) error {
	return unsupported("FreeDMABuffer")
}
