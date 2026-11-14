package usb

import (
	"context"
	"fmt"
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
func (h *DeviceHandle) device(ctx context.Context, fn func(ioDevice) error) error {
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
	err := h.device(ctx, func(d ioDevice) error {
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
	err := h.device(ctx, func(d ioDevice) error {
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
	err := h.device(ctx, func(d ioDevice) error {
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
	return CapNoPacketSizeLim, h.device(ctx, func(ioDevice) error { return nil })
}

// unsupported returns the error for an operation IOKit has no equivalent for.
func unsupported(op string) error {
	return fmt.Errorf("usb: %s: %w", op, ErrUnsupported)
}

// ClaimPort is not supported on macOS: IOKit has no user-space way to keep
// the system from binding drivers to whatever is attached to a hub port. It
// returns an error wrapping ErrUnsupported. To keep drivers off a device,
// capture it with DetachKernelDriver.
func (h *DeviceHandle) ClaimPort(context.Context, int) error {
	return unsupported("ClaimPort")
}

// ReleasePort is not supported on macOS, since ClaimPort is not; it returns an
// error wrapping ErrUnsupported.
func (h *DeviceHandle) ReleasePort(context.Context, int) error {
	return unsupported("ReleasePort")
}

// HubPortInfo reports a hub's downstream ports, read from the registry's
// port entries. It fails unless the handle is a hub's.
func (h *DeviceHandle) HubPortInfo(ctx context.Context) (HubPortInfo, error) {
	var info HubPortInfo
	err := h.device(ctx, func(d ioDevice) error {
		ports, err := d.HubPorts()
		if err != nil {
			return err
		}
		info = HubPortInfo{NumPorts: len(ports), Ports: ports}
		return nil
	})
	return info, err
}

// DropPrivileges is not supported on macOS: IOKit has no per-handle interface
// restriction like usbfs's. It returns an error wrapping ErrUnsupported.
func (h *DeviceHandle) DropPrivileges(context.Context, uint32) error {
	return unsupported("DropPrivileges")
}

// AllocDMABuffer is not supported on macOS; it returns an error wrapping
// ErrUnsupported. Use an ordinary make([]byte, length) instead. IOKit's only
// kernel-mapped transfer memory, from LowLatencyCreateBuffer, serves just its
// low-latency isochronous calls; bulk and interrupt transfers map the
// caller's buffer on every call regardless.
func (h *DeviceHandle) AllocDMABuffer(int) ([]byte, error) {
	return nil, unsupported("AllocDMABuffer")
}

// FreeDMABuffer is not supported on macOS; it returns an error wrapping
// ErrUnsupported.
func (h *DeviceHandle) FreeDMABuffer([]byte) error {
	return unsupported("FreeDMABuffer")
}
