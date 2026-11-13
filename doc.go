// Package usb is a pure-Go (cgo-free) USB library. It provides device
// enumeration, descriptor parsing, synchronous and asynchronous transfers
// (control, bulk, interrupt, isochronous), bulk streams, hotplug, and device
// management. On Linux it is built directly on sysfs and the usbfs ioctl
// interface; on macOS it uses IOKit via purego. It does not use libusb.
//
// # Platform support
//
// Linux is fully supported. macOS supports everything except hub-port control
// (ClaimPort/ReleasePort/HubPortInfo) and the usbfs capability and privilege
// ioctls, which are Linux-only and absent from the macOS DeviceHandle. macOS
// enumeration does not populate Device.Descriptor, Device.MaxPower,
// Interface.Endpoints, or Interface.Driver; read descriptors from an open
// handle instead.
//
// # Endianness
//
// USB wire data is always little-endian and is decoded as such, so this package
// behaves identically on little- and big-endian hosts.
package usb
