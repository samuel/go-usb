package usb

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"samuelks.com/usb/internal/iokit"
)

// Seams over the capture mechanics; tests replace them.
var (
	captureAllowed    = iokit.CaptureAllowed
	awaitReEnumerated = iokit.AwaitReEnumerated
)

// reEnumerateTimeout bounds each wait around a capture or release (drivers
// letting go, interfaces becoming openable, the device coming back), or less
// when ctx's deadline is sooner. Close waits this long for a released device.
// Tests shorten it.
var reEnumerateTimeout = 5 * time.Second

// errCaptureNotAllowed is returned when the process may not capture devices.
var errCaptureNotAllowed = fmt.Errorf("capturing a device from its kernel drivers needs root or the com.apple.vm.device-access entitlement: %w", ErrAccess)

// DetachKernelDriver captures the device from its kernel drivers. macOS
// detaches drivers per device, not per interface: the drivers of the device
// and of all its interfaces are terminated and stay off until the device is
// released, except those of mass-storage interfaces, which macOS does not
// capture. It fails with an error wrapping ErrBusy if interface ifaceNum
// keeps its driver. Interfaces the handle had claimed are claimed again, at
// alternate setting 0, and their in-flight transfers are cancelled. Close,
// or AttachKernelDriver, returns the device to its drivers; so does the
// process exiting.
//
// Capturing needs root or the com.apple.vm.device-access entitlement;
// without either it fails with an error wrapping ErrAccess.
func (h *DeviceHandle) DetachKernelDriver(ctx context.Context, ifaceNum int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	if _, err := h.idev.InterfaceOwner(ifaceNum); err != nil {
		return err
	}
	return h.capture(ctx, ifaceNum)
}

// DetachKernelDriverAndClaimInterface captures the device from its kernel
// drivers, as DetachKernelDriver does, and claims the interface.
func (h *DeviceHandle) DetachKernelDriverAndClaimInterface(ctx context.Context, ifaceNum int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	if _, ok := h.ifaces[ifaceNum]; ok && h.captured {
		return nil
	}
	return h.captureAndClaim(ctx, ifaceNum)
}

// AttachKernelDriver returns a captured device to its kernel drivers. The
// system re-enumerates the device and its drivers claim it again, so every
// interface the handle had claimed is released and its in-flight transfers
// cancelled. It does nothing unless the handle captured the device.
func (h *DeviceHandle) AttachKernelDriver(ctx context.Context, ifaceNum int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	if !h.captured {
		return nil
	}
	return h.release(ctx)
}

// driverBound reports whether a client other than this process holds
// interface ifaceNum open. The caller holds h.mu.
func (h *DeviceHandle) driverBound(ifaceNum int) bool {
	owner, err := h.idev.InterfaceOwner(ifaceNum)
	return err == nil && owner != "" && !strings.HasPrefix(owner, fmt.Sprintf("pid %d,", os.Getpid()))
}

// captureAndClaim captures the device and claims ifaceNum. The caller holds
// h.mu.
func (h *DeviceHandle) captureAndClaim(ctx context.Context, ifaceNum int) error {
	if err := h.capture(ctx, ifaceNum); err != nil {
		return err
	}
	in, err := h.openInterface(ctx, ifaceNum)
	if err != nil {
		return err
	}
	h.ifaces[ifaceNum] = in
	return nil
}

// capture captures the device, unless the handle already has, and waits for
// ifaceNum's driver to let go. The device object survives a capture, but the
// handle's hold on it does not, so the device is reopened and the claimed
// interfaces claimed again. The caller holds h.mu.
func (h *DeviceHandle) capture(ctx context.Context, ifaceNum int) error {
	if !h.captured {
		if !captureAllowed() {
			return errCaptureNotAllowed
		}
		reclaim := slices.Sorted(maps.Keys(h.ifaces))
		errs := h.endHold()
		if err := h.idev.ReEnumerate(iokit.ReEnumerateCapture); err != nil {
			return errors.Join(append(errs, err)...)
		}
		h.captured = true
		if err := h.reopen(ctx, 0); err != nil {
			return err
		}
		for _, n := range reclaim {
			in, err := h.openInterface(ctx, n)
			if err != nil {
				errs = append(errs, fmt.Errorf("usb: failed to reclaim interface %d: %w", n, err))
				continue
			}
			h.ifaces[n] = in
		}
		if err := errors.Join(errs...); err != nil {
			return err
		}
	}
	return h.awaitDetached(ctx, ifaceNum)
}

// release returns the captured device to its drivers. The system replaces
// the device object, so the handle waits for the new one and reopens it, with
// no interface claimed. The caller holds h.mu.
func (h *DeviceHandle) release(ctx context.Context) error {
	errs := h.endHold()
	oldID := h.idev.EntryID()
	err := h.idev.ReEnumerate(iokit.ReEnumerateRelease)
	h.captured = false
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	return errors.Join(append(errs, h.reopen(ctx, oldID))...)
}

// endHold releases every claimed interface, cancelling its transfers, and
// cancels the control transfers in flight, ahead of a capture or release,
// which end them anyway. The caller holds h.mu.
func (h *DeviceHandle) endHold() []error {
	errs := h.releaseInterfaces(slices.Collect(maps.Keys(h.ifaces)))
	h.drain(h.inflightOwnedBy(func(in ioInterface) bool { return in == nil }), func() {})
	return errs
}

// reopen closes the device object and opens the device again, first waiting
// for it to come back under an entry ID other than replacedID, when that is
// nonzero. If the device cannot be reopened the handle is closed, since it
// has nothing left to work on. The caller holds h.mu.
func (h *DeviceHandle) reopen(ctx context.Context, replacedID uint64) error {
	_ = h.idev.Close() // the capture or release already ended this hold on it
	var err error
	if replacedID != 0 {
		err = awaitReEnumerated(h.loc, replacedID, h.reEnumerateTimeout(ctx))
	}
	if err == nil {
		var idev ioDevice
		if idev, err = openDevice(h.loc); err == nil {
			h.idev = idev
			return nil
		}
	}
	h.closed = true
	h.closing.Store(true)
	h.captured = false
	return fmt.Errorf("usb: failed to reopen the device: %w", err)
}

// awaitDetached waits for interface n's driver to let go after a capture.
// The caller holds h.mu.
func (h *DeviceHandle) awaitDetached(ctx context.Context, n int) error {
	deadline := time.Now().Add(h.reEnumerateTimeout(ctx))
	for {
		if !h.driverBound(n) {
			return nil
		}
		if time.Now().After(deadline) {
			owner, _ := h.idev.InterfaceOwner(n)
			return fmt.Errorf("usb: interface %d is still held by %q after capture (macOS does not capture mass-storage interfaces): %w", n, owner, ErrBusy)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// openInterface opens interface n of a device that has just been captured,
// retrying while its drivers terminate and the interface becomes openable. The
// caller holds h.mu.
func (h *DeviceHandle) openInterface(ctx context.Context, n int) (ioInterface, error) {
	deadline := time.Now().Add(h.reEnumerateTimeout(ctx))
	for {
		in, err := h.idev.OpenInterface(n)
		if err == nil || time.Now().After(deadline) {
			return in, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// reEnumerateTimeout returns how long to wait for a re-enumeration step:
// reEnumerateTimeout, or less when ctx's deadline is sooner.
func (h *DeviceHandle) reEnumerateTimeout(ctx context.Context) time.Duration {
	d := reEnumerateTimeout
	if deadline, ok := ctx.Deadline(); ok {
		d = min(d, time.Until(deadline))
	}
	return d
}
