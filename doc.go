// Package usb is a pure-Go (cgo-free) USB library. It provides device
// enumeration, descriptor parsing, synchronous and asynchronous transfers
// (control, bulk, interrupt, isochronous), bulk streams, hotplug, and device
// management. On Linux it is built directly on sysfs and the usbfs ioctl
// interface, on macOS it uses IOKit via purego, and on FreeBSD the ioctls of the
// ugen(4) device nodes. It does not use libusb.
//
// # Platform support
//
// The package supports Linux, macOS, and FreeBSD only; it does not build on
// other systems. Linux is fully supported. On macOS and FreeBSD the DeviceHandle
// has the same methods, but ClaimPort, ReleasePort, DropPrivileges,
// AllocDMABuffer, and FreeDMABuffer return an error wrapping ErrUnsupported. The
// method documentation shown by default describes Linux; select GOOS=darwin or
// GOOS=freebsd to see the behavior there.
//
// On macOS, detaching a kernel driver captures the whole device, which needs root
// (see DeviceHandle.DetachKernelDriver).
//
// On FreeBSD, claiming an interface only makes sure that no kernel driver is
// attached; it does not keep other processes from using the interface. Bulk
// streams are off unless a sysctl turns them on (see DeviceHandle.AllocStreams).
//
// macOS enumeration fills every Device and Interface field except
// Device.Wakeup, which IOKit does not report. An Interface's Driver is the
// client holding it open, which may be a user process ("pid N, name"), and its
// DevNodes are BSD names such as "disk4" and serial devices such as
// "cu.usbmodem1101".
//
// FreeBSD enumeration fills every field except Device.Wakeup, and reads only the
// devices whose nodes the process may open. A driver that uses several
// interfaces is reported only on the first. DevNodes are those of the drivers
// attached below the interface, such as "hidraw0", "input/event3", "cuaU0", and
// "dsp0"; disks are not found, since nothing links them to their USB device.
//
// # Endianness
//
// USB wire data is always little-endian and is decoded as such, so this package
// behaves identically on little- and big-endian hosts.
package usb
