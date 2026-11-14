// Package usb is a pure-Go (cgo-free) USB library. It provides device
// enumeration, descriptor parsing, synchronous and asynchronous transfers
// (control, bulk, interrupt, isochronous), bulk streams, hotplug, and device
// management. On Linux it is built directly on sysfs and the usbfs ioctl
// interface; on macOS it uses IOKit via purego. It does not use libusb.
//
// # Platform support
//
// The package supports Linux and macOS only; it does not build on other
// systems. Linux is fully supported. On macOS the DeviceHandle has the same
// methods, but ClaimPort, ReleasePort, DropPrivileges, AllocDMABuffer, and
// FreeDMABuffer return an error wrapping ErrUnsupported. Detaching a kernel
// driver captures the whole device, which needs root (see
// DeviceHandle.DetachKernelDriver). The method documentation shown by default
// describes Linux; select GOOS=darwin to see the macOS behavior.
//
// macOS enumeration fills every Device and Interface field except
// Device.Wakeup, which IOKit does not report. An Interface's Driver is the
// client holding it open, which may be a user process ("pid N, name"), and its
// DevNodes are BSD names such as "disk4" and serial devices such as
// "cu.usbmodem1101".
//
// # Endianness
//
// USB wire data is always little-endian and is decoded as such, so this package
// behaves identically on little- and big-endian hosts.
package usb
