//go:build linux

// Package usbfs is the Linux kernel I/O backend for the parent usb package, a
// thin layer over the usbfs character device /dev/bus/usb/BBB/DDD and its
// ioctl and URB interface.
//
// DeviceDesc owns a raw file descriptor rather than an *os.File so the fd stays
// out of the Go runtime netpoller, leaving the asynchronous engine free to drive
// its own epoll instance.
//
// Pointers handed to the kernel are passed as uintptr and kept live with
// runtime.KeepAlive rather than runtime.Pinner, which forces the data to escape.
// The package therefore depends on go4.org/unsafe/assume-no-moving-gc, which
// fails the build if a moving GC is ever introduced.
//
// USB wire data is little-endian. The NativeEndian encodings here are in-memory
// C structs the kernel reads in host order, never wire data.
package usbfs
