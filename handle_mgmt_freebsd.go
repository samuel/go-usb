package usb

import (
	"context"
	"errors"
	"fmt"

	"samuelks.com/usb/internal/ugen"
)

// speedFromUgen maps the kernel's speed to a Speed.
func speedFromUgen(s uint8) Speed {
	switch s {
	case ugen.SpeedLow:
		return SpeedLow
	case ugen.SpeedFull:
		return SpeedFull
	case ugen.SpeedHigh:
		return SpeedHigh
	case ugen.SpeedVariable: // wireless USB
		return SpeedWireless
	case ugen.SpeedSuper:
		return SpeedSuper
	default:
		return SpeedUnknown
	}
}

// Speed returns the negotiated bus speed of the device. The kernel does not
// tell SuperSpeedPlus from SuperSpeed; both are SpeedSuper.
func (h *DeviceHandle) Speed(ctx context.Context) (Speed, error) {
	speed := SpeedUnknown
	err := h.device(ctx, func(d ugenDevice) error {
		info, err := d.Info()
		if err == nil {
			speed = speedFromUgen(info.Speed)
		}
		return err
	})
	return speed, err
}

// ConnectInfo reports the device's number on its bus, the D in ugenB.D, and
// whether it is operating at low speed.
func (h *DeviceHandle) ConnectInfo(ctx context.Context) (ConnectInfo, error) {
	var ci ConnectInfo
	err := h.device(ctx, func(d ugenDevice) error {
		info, err := d.Info()
		if err == nil {
			ci = ConnectInfo{DevNum: uint32(info.Index), LowSpeed: info.Speed == ugen.SpeedLow}
		}
		return err
	})
	return ci, err
}

// KernelDriver returns the name and unit of the kernel driver attached to an
// interface, such as "ukbd0", or "" if there is none. A driver that uses several
// interfaces is reported only on the first.
func (h *DeviceHandle) KernelDriver(ctx context.Context, ifaceNum int) (string, error) {
	var driver string
	err := h.device(ctx, func(d ugenDevice) error {
		index, _, err := h.findInterface(ifaceNum)
		if err != nil {
			return err
		}
		driver, err = d.InterfaceDriver(index)
		return err
	})
	return driver, err
}

// Capabilities returns the Cap* bits that hold on FreeBSD: only
// CapNoPacketSizeLim. The other bits describe Linux usbfs features and are never
// set.
func (h *DeviceHandle) Capabilities(ctx context.Context) (uint32, error) {
	return CapNoPacketSizeLim, h.device(ctx, func(ugenDevice) error { return nil })
}

// busDevices returns the devices on a bus. It is a variable so tests can
// substitute a fake.
var busDevices = func(bus uint8) ([]ugen.DeviceInfo, error) {
	paths, err := ugen.Nodes()
	if err != nil {
		return nil, err
	}
	var infos []ugen.DeviceInfo
	for _, path := range paths {
		d, err := ugen.Open(path, true)
		if errors.Is(err, ErrNoDevice) {
			continue // unplugged since the listing
		}
		if err != nil {
			return nil, fmt.Errorf("usb: open %s: %w", path, err)
		}
		info, err := d.Info()
		_ = d.Close() // only read from
		if errors.Is(err, ErrNoDevice) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if info.Bus == bus {
			infos = append(infos, info)
		}
	}
	return infos, nil
}

// HubPortInfo reports a hub's downstream ports. It fails unless the handle is a
// hub's.
func (h *DeviceHandle) HubPortInfo(ctx context.Context) (HubPortInfo, error) {
	var hub HubPortInfo
	err := h.device(ctx, func(d ugenDevice) error {
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Class != classHub {
			return errors.New("usb: device is not a hub")
		}
		n, err := hubNumPorts(d.Request, info.Speed)
		if err != nil {
			return fmt.Errorf("usb: failed to read hub descriptor: %w", err)
		}
		devs, err := busDevices(info.Bus)
		if err != nil {
			return err
		}
		hub = HubPortInfo{NumPorts: n, Ports: make([]byte, n)}
		for _, dev := range devs {
			if dev.HubIndex == info.Index && dev.HubPort >= 1 && int(dev.HubPort) <= n {
				hub.Ports[dev.HubPort-1] = dev.Index
			}
		}
		return nil
	})
	return hub, err
}

// unsupported returns the error for an operation FreeBSD has no equivalent for.
func unsupported(op string) error {
	return fmt.Errorf("usb: %s: %w", op, ErrUnsupported)
}

// ClaimPort is not supported on FreeBSD, which has no way to keep the kernel
// from attaching drivers to whatever is plugged into a hub port. It returns an
// error wrapping ErrUnsupported.
func (h *DeviceHandle) ClaimPort(context.Context, int) error {
	return unsupported("ClaimPort")
}

// ReleasePort is not supported on FreeBSD, since ClaimPort is not; it returns an
// error wrapping ErrUnsupported.
func (h *DeviceHandle) ReleasePort(context.Context, int) error {
	return unsupported("ReleasePort")
}

// DropPrivileges is not supported on FreeBSD, which cannot restrict an open
// device node. It returns an error wrapping ErrUnsupported.
func (h *DeviceHandle) DropPrivileges(context.Context, uint32) error {
	return unsupported("DropPrivileges")
}

// AllocDMABuffer is not supported on FreeBSD; it returns an error wrapping
// ErrUnsupported. Use an ordinary make([]byte, length) instead: the kernel
// copies every transfer through its own buffers.
func (h *DeviceHandle) AllocDMABuffer(int) ([]byte, error) {
	return nil, unsupported("AllocDMABuffer")
}

// FreeDMABuffer is not supported on FreeBSD; it returns an error wrapping
// ErrUnsupported.
func (h *DeviceHandle) FreeDMABuffer([]byte) error {
	return unsupported("FreeDMABuffer")
}
