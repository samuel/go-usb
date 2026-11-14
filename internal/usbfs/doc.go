//go:build linux

// Package usbfs is the Linux kernel I/O backend for the parent usb package, a
// thin layer over the usbfs character device /dev/bus/usb/BBB/DDD and its
// ioctl and URB interface.
//
// DeviceDesc owns a raw file descriptor rather than an *os.File so the fd stays
// out of the Go runtime netpoller, leaving the asynchronous engine free to drive
// its own epoll instance.
//
// Pointers reach the kernel in two ways, and neither uses runtime.Pinner:
//
//   - An ioctl's argument is converted to uintptr inside the unix.Syscall call
//     itself. That is an allowed unsafe.Pointer use: the object stays alive and
//     a goroutine's stack does not move during a syscall, so it needs nothing
//     more, wherever the object lives.
//   - An address the kernel reads from inside an argument struct, such as a
//     transfer's data buffer or a URB's Buffer, is a uintptr the runtime does
//     not track. Its memory must be on the heap, since a goroutine's stack moves
//     when it grows, and must stay reachable until the kernel is done with it.
//     A synchronous call keeps it alive with runtime.KeepAlive and forces it to
//     the heap with escapeToHeap. An asynchronous URB is held by the kernel
//     after SUBMITURB returns, so the URB and its buffer must be heap objects
//     referenced until the URB is reaped; the usb package's transfers do that
//     by keeping both in a struct stored in the handle's transfer map.
//
// Heap objects do not move in today's Go runtime. The package imports
// go4.org/unsafe/assume-no-moving-gc, which panics at program start if the
// runtime ever reports that heap objects can move.
//
// USB wire data is little-endian. The NativeEndian encodings here are in-memory
// C structs the kernel reads in host order, never wire data.
package usbfs
