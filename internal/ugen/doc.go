//go:build freebsd

// Package ugen is the FreeBSD kernel I/O backend for the parent usb package, a
// thin layer over the ugen(4) device nodes /dev/ugenB.D and the ioctls of
// <dev/usb/usb_ioctl.h>.
//
// A Device holds a raw file descriptor for queries and configuration, and
// opens a second one for its transfer engine on the first submit. The engine
// drives the kernel's USB_FS interface: a table of endpoint slots, each holding
// one transfer at a time, that the kernel completes through USB_FS_COMPLETE.
// Both are raw descriptors rather than *os.File, to stay out of the Go runtime
// netpoller; the engine polls its own.
//
// The two descriptors are separate because a configuration change, a reset, or
// an alternate setting change on the first interface makes the kernel destroy
// any descriptor with an active USB_FS table. The engine is stopped around
// those calls, and the control descriptor survives them.
//
// Pointers reach the kernel in two ways, and neither uses runtime.Pinner:
//
//   - An ioctl's argument is converted to uintptr inside the unix.Syscall call
//     itself, an allowed unsafe.Pointer use wherever the object lives.
//   - An address the kernel reads from inside an argument, such as the slot
//     table and the buffer and length arrays it points to, is a uintptr the
//     runtime does not track. Its memory must be on the heap, since goroutine
//     stacks move, and must stay reachable while the kernel may use it.
//
// The kernel copies transfer data in during USB_FS_START and out during
// USB_FS_COMPLETE, and does not touch user memory in between. The engine keeps
// every buffer referenced from submit to completion regardless, since
// USB_FS_COMPLETE needs it.
//
// Heap objects do not move in today's Go runtime. The package imports
// go4.org/unsafe/assume-no-moving-gc, which panics at program start if the
// runtime ever reports that heap objects can move.
package ugen
