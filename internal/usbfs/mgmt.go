//go:build linux

package usbfs

import (
	"context"
	"fmt"
	"runtime"
	"unsafe"
)

// ResetDevice performs a port reset to reinitialize the device. The kernel
// re-enumerates it: the handle stays valid if the descriptors are unchanged,
// otherwise the device is treated as disconnected and the ioctl fails, usually
// with ENODEV, and the caller must close and reopen.
func (d *DeviceDesc) ResetDevice(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := ioctl(d.fd, USBDEVFS_RESET, nil); err != nil {
		return fmt.Errorf("usb: failed to reset device: %w", err)
	}
	return nil
}

// DetachKernelDriver disconnects the kernel driver bound to an interface. It is
// the inverse of AttachKernelDriver.
func (d *DeviceDesc) DetachKernelDriver(ctx context.Context, ifaceNum int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	command := usbfsIoctl{
		Iface: int32(ifaceNum),
		Code:  uint32(USBDEVFS_DISCONNECT),
		Data:  0,
	}
	_, err := ioctl(d.fd, USBDEVFS_IOCTL, unsafe.Pointer(&command))
	runtime.KeepAlive(&command)
	if err != nil {
		return fmt.Errorf("usb: failed to detach kernel driver from interface %d: %w", ifaceNum, err)
	}
	return nil
}

// ClaimPort claims a 1-based downstream port so the kernel will not bind drivers
// to the device attached there. It is issued on the hub's own handle.
func (d *DeviceDesc) ClaimPort(ctx context.Context, port int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p := uint32(port)
	_, err := ioctl(d.fd, USBDEVFS_CLAIM_PORT, unsafe.Pointer(&p))
	runtime.KeepAlive(&p)
	if err != nil {
		return fmt.Errorf("usb: failed to claim port %d: %w", port, err)
	}
	return nil
}

// ReleasePort releases a 1-based port previously claimed with ClaimPort.
func (d *DeviceDesc) ReleasePort(ctx context.Context, port int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p := uint32(port)
	_, err := ioctl(d.fd, USBDEVFS_RELEASE_PORT, unsafe.Pointer(&p))
	runtime.KeepAlive(&p)
	if err != nil {
		return fmt.Errorf("usb: failed to release port %d: %w", port, err)
	}
	return nil
}

// usbfsConnectInfo mirrors the kernel struct usbdevfs_connectinfo:
//
//	struct usbdevfs_connectinfo { unsigned int devnum; unsigned char slow; };
//
// The trailing padding makes the Go layout match the kernel's 8-byte size.
type usbfsConnectInfo struct {
	DevNum uint32
	Slow   uint8
	_      [3]byte
}

// ConnectInfo reports the device number the kernel assigned and whether the
// device is operating at low speed.
func (d *DeviceDesc) ConnectInfo(ctx context.Context) (devNum uint32, lowSpeed bool, err error) {
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	var ci usbfsConnectInfo
	if _, err := ioctl(d.fd, USBDEVFS_CONNECTINFO, unsafe.Pointer(&ci)); err != nil {
		return 0, false, fmt.Errorf("usb: failed to get connect info: %w", err)
	}
	return ci.DevNum, ci.Slow != 0, nil
}

// usbfsHubPortInfo mirrors the kernel struct usbdevfs_hub_portinfo:
//
//	struct usbdevfs_hub_portinfo { char nports; char port[127]; };
type usbfsHubPortInfo struct {
	NumPorts uint8
	Port     [127]byte
}

// HubPortInfo reports the number of downstream ports on a hub and, for each, the
// device number connected to it, or 0 when the port is empty. The returned slice
// is indexed from 0 for ports 1 to numPorts. It is issued on a hub's own handle
// and fails on other devices.
func (d *DeviceDesc) HubPortInfo(ctx context.Context) (numPorts int, ports []byte, err error) {
	if err := ctx.Err(); err != nil {
		return 0, nil, err
	}
	var info usbfsHubPortInfo
	if _, err := ioctl(d.fd, USBDEVFS_HUB_PORTINFO, unsafe.Pointer(&info)); err != nil {
		return 0, nil, fmt.Errorf("usb: failed to get hub port info: %w", err)
	}
	n := min(int(info.NumPorts), len(info.Port))
	ports = make([]byte, n)
	copy(ports, info.Port[:n])
	return n, ports, nil
}

// DropPrivileges irreversibly restricts the file descriptor to the interfaces
// whose bit is set in allowedInterfacesMask. It may be reissued only to narrow the
// mask further; pass ^uint32(0) to drop privileges while still allowing every
// interface.
func (d *DeviceDesc) DropPrivileges(ctx context.Context, allowedInterfacesMask uint32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	mask := allowedInterfacesMask
	_, err := ioctl(d.fd, USBDEVFS_DROP_PRIVILEGES, unsafe.Pointer(&mask))
	runtime.KeepAlive(&mask)
	if err != nil {
		return fmt.Errorf("usb: failed to drop privileges: %w", err)
	}
	return nil
}
