package usb

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"samuelks.com/usb/internal/iokit"
)

// DeviceHandle is an open handle to a USB device, through which transfers and
// configuration operations are performed.
//
// It is safe for concurrent use. A mutex serializes every IOUSBLib call, since
// IOUSBLib is not documented as thread-safe, but no call holds it while a
// transfer is awaited, so IN and OUT transfers run concurrently and every
// transfer honors ctx cancellation.
//
// When another client already has the device open (a hub driver, for one),
// the handle is shared: control transfers, interface claims, and queries work,
// but SetConfiguration and Reset fail with ErrAccess.
//
// Detaching kernel drivers captures the whole device; see DetachKernelDriver.
// ClaimPort, ReleasePort, DropPrivileges, and the DMA-buffer operations have no
// IOKit equivalent and return an error wrapping ErrUnsupported.
type DeviceHandle struct {
	dev        *Device
	loc        uint32 // locationID
	autoDetach bool

	mu     sync.Mutex
	idev   ioDevice
	ifaces map[int]ioInterface // claimed interfaces, by bInterfaceNumber
	closed bool
	// captured reports that the handle captured the device from its kernel
	// drivers, so Close must release it.
	captured bool

	// closing is set when Close begins, so the transfers it aborts report
	// ErrHandleClosed. Completions read it without taking mu, which Close holds.
	closing atomic.Bool

	// amu guards the in-flight async transfer set. It is distinct from mu so a
	// completion callback never contends with Close.
	amu      sync.Mutex
	inflight map[asyncTransfer]struct{}
}

// asyncTransfer is implemented by Transfer and IsoTransfer so teardown can
// abort and, if need be, force-complete whichever kind is still in flight.
type asyncTransfer interface {
	// owner returns the claimed interface the transfer was submitted on.
	owner() ioInterface
	// abort asks IOKit to abort the transfer. The caller holds h.mu.
	abort() error
	Done() <-chan struct{}
	// failOnClose force-completes the transfer as cancelled and forgets its
	// IOKit completion. The caller holds h.mu.
	failOnClose()
}

// errShared is returned by the operations a shared handle cannot perform.
var errShared = fmt.Errorf("device is open in another client: %w", ErrAccess)

// drainTimeout bounds how long teardown waits for aborted transfers to deliver
// their completions before force-completing them. Tests shorten it.
var drainTimeout = time.Second

// Open opens the device for I/O. The device must have a DevPath, which
// enumeration populates for every device IOKit exposes.
func (d *Device) Open(opts ...OpenOption) (*DeviceHandle, error) {
	var cfg openConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	loc, err := parseLocationID(d.DevPath)
	if err != nil {
		return nil, err
	}
	idev, err := openDevice(loc)
	if err != nil {
		return nil, fmt.Errorf("usb: failed to open %s: %w", d.DevPath, err)
	}
	return &DeviceHandle{
		dev:        d,
		loc:        loc,
		autoDetach: cfg.autoDetach,
		idev:       idev,
		ifaces:     map[int]ioInterface{},
		inflight:   map[asyncTransfer]struct{}{},
	}, nil
}

// parseLocationID extracts the locationID from an "iokit://<n>" DevPath.
func parseLocationID(devPath string) (uint32, error) {
	s, ok := strings.CutPrefix(devPath, "iokit://")
	if !ok {
		return 0, errors.New("usb: device has no IOKit location (not openable)")
	}
	v, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("usb: invalid IOKit device path %q: %w", devPath, err)
	}
	return uint32(v), nil
}

// Device returns the Device this handle was opened from.
func (h *DeviceHandle) Device() *Device { return h.dev }

// Close aborts in-flight transfers, releases every claimed interface, returns
// a captured device to its kernel drivers, waiting for it to re-enumerate,
// and closes the device. Every transfer has completed when it returns, those
// it aborted with ErrHandleClosed. It is idempotent.
func (h *DeviceHandle) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil
	}
	h.closed = true
	h.closing.Store(true)
	errs := h.releaseInterfaces(slices.Collect(maps.Keys(h.ifaces)))
	// Control transfers belong to no interface; drain them while the run loop
	// still delivers their completions.
	h.drain(h.inflightOwnedBy(func(in ioInterface) bool { return in == nil }), func() {})
	var releasedID uint64 // the device object a release replaces
	if h.captured {
		oldID := h.idev.EntryID()
		if err := h.idev.ReEnumerate(iokit.ReEnumerateRelease); err != nil {
			errs = append(errs, fmt.Errorf("usb: failed to release captured device: %w", err))
		} else {
			releasedID = oldID
		}
		h.captured = false
	}
	// Closing the device also stops the run loop.
	if err := h.idev.Close(); err != nil {
		errs = append(errs, fmt.Errorf("usb: failed to close device: %w", err))
	}
	// Wait for the released device to come back with its drivers, so it can
	// be reopened as soon as Close returns.
	if releasedID != 0 {
		if err := awaitReEnumerated(h.loc, releasedID, reEnumerateTimeout); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// releaseInterfaces closes claimed interfaces without leaving a transfer
// pending or a buffer in use by the hardware. It aborts the interfaces'
// in-flight transfers and waits, up to drainTimeout, for their completions,
// which arrive through each interface's own event source and so must be
// awaited before the interface closes. Closing an interface ends any I/O still
// on it, so the stragglers are then force-completed. The caller holds h.mu and
// the run loop must still be running.
func (h *DeviceHandle) releaseInterfaces(nums []int) []error {
	owned := map[ioInterface]bool{}
	for _, n := range nums {
		owned[h.ifaces[n]] = true
	}
	var errs []error
	h.drain(h.inflightOwnedBy(func(in ioInterface) bool { return owned[in] }), func() {
		for _, n := range nums {
			if err := h.ifaces[n].Close(); err != nil {
				errs = append(errs, fmt.Errorf("usb: failed to release interface %d: %w", n, err))
			}
			delete(h.ifaces, n)
		}
	})
	return errs
}

// inflightOwnedBy returns the in-flight transfers whose owning interface, nil
// for a control transfer, satisfies match.
func (h *DeviceHandle) inflightOwnedBy(match func(ioInterface) bool) []asyncTransfer {
	h.amu.Lock()
	defer h.amu.Unlock()
	var ts []asyncTransfer
	for t := range h.inflight {
		if match(t.owner()) {
			ts = append(ts, t)
		}
	}
	return ts
}

// drain aborts victims and waits up to drainTimeout for their completions,
// then runs release, which ends whatever I/O is still pending (closing the
// interfaces), and force-completes the stragglers. The caller holds h.mu and
// the run loop must still be running.
func (h *DeviceHandle) drain(victims []asyncTransfer, release func()) {
	for _, t := range victims {
		_ = t.abort() // best effort; release ends the I/O anyway
	}
	timer := time.NewTimer(drainTimeout)
	defer timer.Stop()
wait:
	for _, t := range victims {
		select {
		case <-t.Done():
		case <-timer.C:
			break wait
		}
	}
	release()
	for _, t := range victims {
		t.failOnClose() // a no-op for a transfer that already completed
	}
}

// claimed reports whether in is still a claimed interface of an open handle,
// or, for a nil in (a control transfer), whether the handle is open. The
// caller holds h.mu.
func (h *DeviceHandle) claimed(in ioInterface) bool {
	if in == nil {
		return !h.closed
	}
	return !h.closed && h.ifaces[in.Number()] == in
}

// ControlTransfer performs a synchronous control transfer on endpoint zero and
// returns the number of bytes transferred. IOKit's own timeouts come from the
// ctx deadline, and cancelling ctx aborts the transfer; either way it returns
// ctx.Err() once IOKit is done with data. Close also ends it. The handle lock
// is not held while it waits, so other operations proceed meanwhile.
func (h *DeviceHandle) ControlTransfer(ctx context.Context, requestType, request byte, value, index uint16, data []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(data) > maxControlData {
		return 0, fmt.Errorf("usb: control data length %d exceeds wLength max %d", len(data), maxControlData)
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return 0, ErrHandleClosed
	}
	t := &Transfer{h: h, buf: data, done: make(chan struct{})}
	h.amu.Lock()
	h.inflight[t] = struct{}{}
	h.amu.Unlock()
	var err error
	t.cid, err = h.idev.SubmitControl(requestType, request, value, index, data, ctxTimeoutMs(ctx),
		func(result uint32, n int) { t.complete(result, n) })
	if err != nil {
		h.amu.Lock()
		delete(h.inflight, t)
		h.amu.Unlock()
		h.mu.Unlock()
		return 0, err
	}
	h.mu.Unlock()
	return t.syncWait(ctx)
}

// BulkTransfer performs a synchronous bulk transfer on the given endpoint of a
// claimed interface and returns the number of bytes transferred. It is an
// asynchronous transfer awaited without the handle lock, so IN and OUT
// transfers run concurrently. Cancelling ctx, or its deadline passing, aborts
// the endpoint's pipe and returns ctx.Err() once IOKit is done with data.
// Close also ends it.
func (h *DeviceHandle) BulkTransfer(ctx context.Context, endpoint int, dir Direction, data []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	t, err := h.submitAsync(endpoint, dir, data, nil)
	if err != nil {
		return 0, err
	}
	return t.syncWait(ctx)
}

// InterruptTransfer performs a synchronous interrupt transfer on the given
// endpoint of a claimed interface and returns the number of bytes transferred,
// with the same cancellation behavior as BulkTransfer.
func (h *DeviceHandle) InterruptTransfer(ctx context.Context, endpoint int, dir Direction, data []byte) (int, error) {
	return h.BulkTransfer(ctx, endpoint, dir, data)
}

// ctxTimeoutMs returns the milliseconds until ctx's deadline, clamped to
// [1, MaxUint32], or 0, which IOKit reads as no timeout, when ctx has none.
func ctxTimeoutMs(ctx context.Context) uint32 {
	deadline, ok := ctx.Deadline()
	if !ok {
		return 0
	}
	return uint32(min(max(time.Until(deadline).Milliseconds(), 1), math.MaxUint32))
}

// ClaimInterface opens an interface so its endpoints can be used. It fails when a
// kernel driver already owns the interface exclusively, which is the case for
// most interfaces on a typical Mac, unless the handle was opened with
// WithAutoDetachKernelDriver, which then captures the device first (see
// DetachKernelDriver).
func (h *DeviceHandle) ClaimInterface(ctx context.Context, ifaceNum int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	if _, ok := h.ifaces[ifaceNum]; ok {
		return nil
	}
	if h.autoDetach && h.driverBound(ifaceNum) {
		return h.captureAndClaim(ctx, ifaceNum)
	}
	in, err := h.idev.OpenInterface(ifaceNum)
	if err != nil {
		return err
	}
	h.ifaces[ifaceNum] = in
	return nil
}

// ReleaseInterface closes a previously claimed interface.
func (h *DeviceHandle) ReleaseInterface(ctx context.Context, ifaceNum int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	if _, ok := h.ifaces[ifaceNum]; !ok {
		return nil
	}
	return errors.Join(h.releaseInterfaces([]int{ifaceNum})...)
}

// SetInterfaceAltSetting selects an alternate setting for a claimed interface.
func (h *DeviceHandle) SetInterfaceAltSetting(ctx context.Context, ifaceNum, altSetting int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	in, ok := h.ifaces[ifaceNum]
	if !ok {
		return fmt.Errorf("usb: interface %d is not claimed", ifaceNum)
	}
	return in.SetAlternate(altSetting)
}

// SetConfiguration selects the active configuration by its bConfigurationValue.
// Like Linux usbfs, it refuses while any interface is claimed, since changing
// the configuration replaces every interface.
func (h *DeviceHandle) SetConfiguration(ctx context.Context, config int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	if len(h.ifaces) != 0 {
		return errors.New("usb: release all claimed interfaces before SetConfiguration")
	}
	if !h.idev.Opened() {
		return fmt.Errorf("usb: SetConfiguration: %w", errShared)
	}
	return h.idev.SetConfiguration(uint8(config))
}

// ActiveConfiguration returns the device's current bConfigurationValue.
func (h *DeviceHandle) ActiveConfiguration(ctx context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return 0, ErrHandleClosed
	}
	cfg, err := h.idev.GetConfiguration()
	return int(cfg), err
}

// Reset performs a device reset. It first releases every claimed interface,
// completing their in-flight transfers, since a reset invalidates them. The
// system re-enumerates the device, so the handle must be closed and the device
// reopened afterwards.
func (h *DeviceHandle) Reset(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	if !h.idev.Opened() {
		return fmt.Errorf("usb: Reset: %w", errShared)
	}
	errs := h.releaseInterfaces(slices.Collect(maps.Keys(h.ifaces)))
	if err := h.idev.Reset(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// ClearHalt clears a halt condition on a stalled endpoint of a claimed
// interface.
func (h *DeviceHandle) ClearHalt(ctx context.Context, endpoint int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	in, err := h.ifaceForEndpoint(uint8(endpoint))
	if err != nil {
		return err
	}
	return in.ClearHalt(uint8(endpoint))
}

// ResetEndpoint resets an endpoint's data toggle without issuing a device
// request.
func (h *DeviceHandle) ResetEndpoint(ctx context.Context, endpoint int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	in, err := h.ifaceForEndpoint(uint8(endpoint))
	if err != nil {
		return err
	}
	return in.ResetEndpoint(uint8(endpoint))
}

// ifaceForEndpoint returns the claimed interface owning an endpoint address. The
// caller must hold h.mu.
func (h *DeviceHandle) ifaceForEndpoint(addr uint8) (ioInterface, error) {
	for _, in := range h.ifaces {
		if in.HasEndpoint(addr) {
			return in, nil
		}
	}
	return nil, fmt.Errorf("usb: no claimed interface has endpoint %#x", addr)
}
