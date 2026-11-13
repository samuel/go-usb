package usb

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"samuelks.com/usb/internal/iokit"
)

// DeviceHandle is an open handle to a USB device, through which transfers and
// configuration operations are performed.
//
// It is safe for concurrent use, but because IOUSBLib is not thread-safe a single
// mutex serializes every operation, so concurrent IN and OUT transfers do not run
// in parallel. Synchronous transfers check ctx before issuing the underlying
// IOKit call but cannot interrupt it once it begins, so a hung device blocks
// until IOKit returns. Hub-port control and the capability and privilege
// operations are Linux-only and absent here.
type DeviceHandle struct {
	dev *Device

	mu     sync.Mutex
	idev   *iokit.Device
	ifaces map[int]*iokit.Interface // claimed interfaces, by bInterfaceNumber
	closed bool

	// amu guards the in-flight async transfer set. It is distinct from mu so a
	// completion callback never contends with Close.
	amu      sync.Mutex
	inflight map[asyncTransfer]struct{}
}

// asyncTransfer is implemented by Transfer and IsoTransfer so Close can fail
// whichever kind is still in flight.
type asyncTransfer interface {
	failOnClose()
}

// Open opens the device for I/O. The device must have a DevPath, which
// enumeration populates for every device IOKit exposes.
func (d *Device) Open(opts ...OpenOption) (*DeviceHandle, error) {
	var cfg openConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	// WithAutoDetachKernelDriver has no macOS equivalent and is ignored.
	loc, err := parseLocationID(d.DevPath)
	if err != nil {
		return nil, err
	}
	idev, err := iokit.OpenDevice(loc)
	if err != nil {
		return nil, fmt.Errorf("usb: failed to open %s: %w", d.DevPath, err)
	}
	return &DeviceHandle{
		dev:      d,
		idev:     idev,
		ifaces:   map[int]*iokit.Interface{},
		inflight: map[asyncTransfer]struct{}{},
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

// Close fails any in-flight async transfers, releases every claimed interface,
// and closes the device. It is idempotent.
func (h *DeviceHandle) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true

	// Stop the run loop first so no completion callback can fire during
	// teardown, then fail the remaining transfers so their Wait returns.
	h.idev.StopAsync()
	h.amu.Lock()
	pending := make([]asyncTransfer, 0, len(h.inflight))
	for t := range h.inflight {
		pending = append(pending, t)
	}
	h.amu.Unlock()
	for _, t := range pending {
		t.failOnClose()
	}

	var errs []error
	for num, in := range h.ifaces {
		if err := in.Close(); err != nil {
			errs = append(errs, fmt.Errorf("usb: failed to release interface %d: %w", num, err))
		}
		delete(h.ifaces, num)
	}
	if err := h.idev.Close(); err != nil {
		errs = append(errs, fmt.Errorf("usb: failed to close device: %w", err))
	}
	h.mu.Unlock()
	return errors.Join(errs...)
}

// ControlTransfer performs a synchronous control transfer on endpoint zero and
// returns the number of bytes transferred. ctx is checked before the transfer
// begins but cannot interrupt it.
func (h *DeviceHandle) ControlTransfer(ctx context.Context, requestType, request byte, value, index uint16, data []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return 0, ErrHandleClosed
	}
	return h.idev.Control(requestType, request, value, index, data)
}

// BulkTransfer performs a synchronous bulk transfer on the given endpoint of a
// claimed interface and returns the number of bytes transferred. ctx is checked
// before the transfer begins but cannot interrupt it.
func (h *DeviceHandle) BulkTransfer(ctx context.Context, endpoint int, dir Direction, data []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return 0, ErrHandleClosed
	}
	addr := uint8(endpoint) | uint8(dir)
	in, err := h.ifaceForEndpoint(addr)
	if err != nil {
		return 0, err
	}
	if dir == DirectionIn {
		return in.Read(addr, data)
	}
	return in.Write(addr, data)
}

// InterruptTransfer performs a synchronous interrupt transfer on the given
// endpoint of a claimed interface and returns the number of bytes transferred.
// ctx is checked before the transfer begins but cannot interrupt it.
func (h *DeviceHandle) InterruptTransfer(ctx context.Context, endpoint int, dir Direction, data []byte) (int, error) {
	return h.BulkTransfer(ctx, endpoint, dir, data)
}

// ClaimInterface opens an interface so its endpoints can be used. It fails when a
// kernel driver already owns the interface exclusively, which is the case for
// most interfaces on a typical Mac.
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
	in, ok := h.ifaces[ifaceNum]
	if !ok {
		return nil
	}
	delete(h.ifaces, ifaceNum)
	return in.Close()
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
func (h *DeviceHandle) SetConfiguration(ctx context.Context, config int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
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

// Reset performs a device reset. The system re-enumerates the device, so the
// handle must be closed and the device reopened afterwards.
func (h *DeviceHandle) Reset(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	return h.idev.Reset()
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
func (h *DeviceHandle) ifaceForEndpoint(addr uint8) (*iokit.Interface, error) {
	for _, in := range h.ifaces {
		if in.HasEndpoint(addr) {
			return in, nil
		}
	}
	return nil, fmt.Errorf("usb: no claimed interface has endpoint %#x", addr)
}
