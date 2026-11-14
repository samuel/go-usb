package usb

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"samuelks.com/usb/internal/usbfs"
)

// usbDevice is the subset of *usbfs.DeviceDesc that DeviceHandle depends on,
// kept as an interface so tests can substitute a fake.
type usbDevice interface {
	Close() error
	ClaimInterface(ctx context.Context, ifaceNum int) error
	ReleaseInterface(ctx context.Context, ifaceNum int) error
	DetachKernelDriverAndClaimInterface(ctx context.Context, ifaceNum int) error
	AttachKernelDriver(ctx context.Context, ifaceNum int) error
	DetachKernelDriver(ctx context.Context, ifaceNum int) error
	SetInterfaceAlt(iface, altsetting int) error
	SetConfiguration(ctx context.Context, config int) error
	ResetDevice(ctx context.Context) error
	ClaimPort(ctx context.Context, port int) error
	ReleasePort(ctx context.Context, port int) error
	ConnectInfo(ctx context.Context) (devNum uint32, lowSpeed bool, err error)
	HubPortInfo(ctx context.Context) (numPorts int, ports []byte, err error)
	DropPrivileges(ctx context.Context, allowedInterfacesMask uint32) error
	Driver(ifno int) (string, error)
	Capabilities(ctx context.Context) (uint32, error)
	Speed(ctx context.Context) (usbfs.USBFSSpeed, error)
	ClearHalt(ctx context.Context, endpoint int) error
	ResetEndpoint(ctx context.Context, endpoint int) error
	StartAsync(onComplete func(*usbfs.URB)) error
	SubmitURB(u *usbfs.URB) error
	DiscardURB(u *usbfs.URB) error
	AllocStreams(numStreams uint32, endpoints []byte) (int, error)
	FreeStreams(endpoints []byte) error
	MmapBuffer(length int) ([]byte, error)
	MunmapBuffer(b []byte) error
}

// openDevice opens the device node at path. It is a variable so tests can
// substitute a fake.
var openDevice = func(path string) (usbDevice, error) {
	d, err := usbfs.OpenDevice(path)
	if err != nil {
		return nil, err
	}
	return d, nil
}

// Open opens the device for I/O. The device must have a DevPath, which
// enumeration populates only for devices that expose a bus and device number.
func (d *Device) Open(opts ...OpenOption) (*DeviceHandle, error) {
	if d.DevPath == "" {
		return nil, errors.New("usb: device has no device node path (not openable)")
	}
	var cfg openConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	desc, err := openDevice(d.DevPath)
	if err != nil {
		return nil, fmt.Errorf("usb: failed to open %s: %w", d.DevPath, err)
	}
	return &DeviceHandle{
		dev:        d,
		desc:       desc,
		autoDetach: cfg.autoDetach,
		claimed:    map[int]struct{}{},
		detached:   map[int]struct{}{},
		transfers:  map[uintptr]completer{},
	}, nil
}

// DeviceHandle is an open handle to a USB device, through which transfers and
// configuration operations are performed. It is safe for concurrent use:
// control-plane operations are serialized, while transfers may run concurrently,
// for example simultaneous IN and OUT on different endpoints. Every transfer,
// synchronous or not, honors ctx cancellation and is ended by Close.
//
// An endpoint argument may be the endpoint number or its full
// bEndpointAddress; an address whose direction bit disagrees with dir is an
// error.
type DeviceHandle struct {
	dev        *Device
	desc       usbDevice
	autoDetach bool

	mu       sync.Mutex
	claimed  map[int]struct{} // interfaces to release on Close
	detached map[int]struct{} // interfaces whose driver to reattach on Close
	closed   bool

	// closing is set when Close begins, so the transfers it ends report
	// ErrHandleClosed. Completions read it without taking mu, which Close holds.
	closing atomic.Bool

	// fdMu guards the device fd for the users that run outside mu (Cancel,
	// stream and DMA buffer setup). Each holds a read lock across its ioctl; Close
	// takes the write lock before closing the fd, so no ioctl can reach a
	// closed, possibly reused, fd number. Lock order: fdMu before a transfer's
	// mutex.
	fdMu     sync.RWMutex
	fdClosed bool

	// amu guards the async transfer state. It is distinct from mu, which Close
	// holds throughout, so a completion never waits on Close.
	amu          sync.Mutex
	transfers    map[uintptr]completer // in-flight transfers, keyed by URB id
	nextID       uintptr
	asyncStarted bool
	asyncClosed  bool

	// urbPool recycles *usbfs.URB structs so the async hot path allocates no URB
	// header. See getURB and putURB.
	urbPool sync.Pool
}

// Device returns the Device this handle was opened from.
func (h *DeviceHandle) Device() *Device {
	return h.dev
}

// ClaimInterface claims an interface so its endpoints can be used. It fails
// with ErrBusy when a kernel driver is bound to the interface, unless the
// handle was opened with WithAutoDetachKernelDriver, which detaches the driver
// first and reattaches it on Close.
func (h *DeviceHandle) ClaimInterface(ctx context.Context, ifaceNum int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	if h.autoDetach {
		return h.detachAndClaim(ctx, ifaceNum)
	}
	if err := h.desc.ClaimInterface(ctx, ifaceNum); err != nil {
		return err
	}
	h.claimed[ifaceNum] = struct{}{}
	return nil
}

// ReleaseInterface releases a previously claimed interface.
func (h *DeviceHandle) ReleaseInterface(ctx context.Context, ifaceNum int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	if err := h.desc.ReleaseInterface(ctx, ifaceNum); err != nil {
		return err
	}
	delete(h.claimed, ifaceNum)
	return nil
}

// DetachKernelDriverAndClaimInterface detaches any bound kernel driver and
// claims the interface in one operation. The driver is reattached on Close.
func (h *DeviceHandle) DetachKernelDriverAndClaimInterface(ctx context.Context, ifaceNum int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	return h.detachAndClaim(ctx, ifaceNum)
}

// detachAndClaim detaches any bound kernel driver and claims the interface. A
// detach is recorded for Close to reverse only when a driver other than usbfs
// was actually bound: reattaching an interface that had no driver would make
// the kernel bind one the user may have deliberately unbound. The caller holds
// h.mu.
func (h *DeviceHandle) detachAndClaim(ctx context.Context, ifaceNum int) error {
	// An unknown driver is treated as none, so Close never binds a driver
	// that was not there.
	driver, _ := h.desc.Driver(ifaceNum)
	if err := h.desc.DetachKernelDriverAndClaimInterface(ctx, ifaceNum); err != nil {
		return err
	}
	h.claimed[ifaceNum] = struct{}{}
	if driver != "" && driver != "usbfs" {
		h.detached[ifaceNum] = struct{}{}
	}
	return nil
}

// AttachKernelDriver asks the kernel to bind a matching driver to an interface
// (USBDEVFS_CONNECT), reversing DetachKernelDriver.
func (h *DeviceHandle) AttachKernelDriver(ctx context.Context, ifaceNum int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	if err := h.desc.AttachKernelDriver(ctx, ifaceNum); err != nil {
		return err
	}
	delete(h.detached, ifaceNum)
	return nil
}

// DetachKernelDriver disconnects the kernel driver bound to an interface without
// claiming it. The driver is reattached on Close.
func (h *DeviceHandle) DetachKernelDriver(ctx context.Context, ifaceNum int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	if err := h.desc.DetachKernelDriver(ctx, ifaceNum); err != nil {
		return err
	}
	h.detached[ifaceNum] = struct{}{}
	return nil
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
	return h.desc.SetInterfaceAlt(ifaceNum, altSetting)
}

// ActiveConfiguration returns the device's current bConfigurationValue.
func (h *DeviceHandle) ActiveConfiguration(ctx context.Context) (int, error) {
	var cfg [1]byte
	if _, err := h.ControlTransfer(ctx, reqDirIn, reqGetConfiguration, 0, 0, cfg[:]); err != nil {
		return 0, err
	}
	return int(cfg[0]), nil
}

// SetConfiguration selects the active configuration by its bConfigurationValue.
func (h *DeviceHandle) SetConfiguration(ctx context.Context, config int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	return h.desc.SetConfiguration(ctx, config)
}

// Reset performs a port reset of the device. The kernel re-enumerates it: the
// handle stays usable if the descriptors are unchanged, otherwise Reset fails
// and the caller must close the handle and reopen the device.
func (h *DeviceHandle) Reset(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	return h.desc.ResetDevice(ctx)
}

// ClaimPort claims a 1-based downstream port of a hub so the kernel will not
// bind drivers to whatever is attached to it. The handle must be a hub's.
func (h *DeviceHandle) ClaimPort(ctx context.Context, port int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	return h.desc.ClaimPort(ctx, port)
}

// ReleasePort releases a 1-based port previously claimed with ClaimPort.
func (h *DeviceHandle) ReleasePort(ctx context.Context, port int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	return h.desc.ReleasePort(ctx, port)
}

// ConnectInfo reports the kernel-assigned device number and whether the device
// is operating at low speed.
func (h *DeviceHandle) ConnectInfo(ctx context.Context) (ConnectInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ConnectInfo{}, ErrHandleClosed
	}
	devNum, lowSpeed, err := h.desc.ConnectInfo(ctx)
	if err != nil {
		return ConnectInfo{}, err
	}
	return ConnectInfo{DevNum: devNum, LowSpeed: lowSpeed}, nil
}

// HubPortInfo reports a hub's downstream port mapping. It fails unless the
// handle is a hub's.
func (h *DeviceHandle) HubPortInfo(ctx context.Context) (HubPortInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return HubPortInfo{}, ErrHandleClosed
	}
	numPorts, ports, err := h.desc.HubPortInfo(ctx)
	if err != nil {
		return HubPortInfo{}, err
	}
	return HubPortInfo{NumPorts: numPorts, Ports: ports}, nil
}

// DropPrivileges irreversibly restricts the handle to the interfaces whose bit
// is set in allowedInterfacesMask. It may be reissued only to narrow the mask
// further; pass ^uint32(0) to drop privileges while still allowing every
// interface.
func (h *DeviceHandle) DropPrivileges(ctx context.Context, allowedInterfacesMask uint32) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	return h.desc.DropPrivileges(ctx, allowedInterfacesMask)
}

// KernelDriver returns the name of the kernel driver bound to an interface, or
// "" if none is.
func (h *DeviceHandle) KernelDriver(ctx context.Context, ifaceNum int) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return "", ErrHandleClosed
	}
	return h.desc.Driver(ifaceNum)
}

// Capabilities returns the usbfs capability bitmask for the device, a
// combination of the Cap* bits.
func (h *DeviceHandle) Capabilities(ctx context.Context) (uint32, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return 0, ErrHandleClosed
	}
	return h.desc.Capabilities(ctx)
}

// Speed returns the negotiated bus speed of the device.
func (h *DeviceHandle) Speed(ctx context.Context) (Speed, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return SpeedUnknown, ErrHandleClosed
	}
	s, err := h.desc.Speed(ctx)
	return Speed(s), err
}

// ControlTransfer performs a synchronous control transfer on endpoint zero and
// returns the number of bytes transferred. Cancelling ctx, or its deadline
// passing, ends the transfer with ctx.Err() once the kernel is done with data;
// Close ends it with ErrHandleClosed. With neither it blocks until the transfer
// completes.
func (h *DeviceHandle) ControlTransfer(ctx context.Context, requestType, request byte, value, index uint16, data []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(data) > maxControlData {
		return 0, fmt.Errorf("usb: control data length %d exceeds wLength max %d", len(data), maxControlData)
	}
	// A control URB's buffer is the 8-byte setup packet followed by the data
	// stage; the kernel reports the data stage's length alone.
	buf := make([]byte, controlSetupSize+len(data))
	buf[0], buf[1] = requestType, request
	binary.LittleEndian.PutUint16(buf[2:], value)
	binary.LittleEndian.PutUint16(buf[4:], index)
	binary.LittleEndian.PutUint16(buf[6:], uint16(len(data)))
	in := requestType&reqDirIn != 0
	if !in {
		copy(buf[controlSetupSize:], data)
	}
	t, err := h.submitBuffer(usbfs.URBTypeControl, 0, 0, 0, buf)
	if err != nil {
		return 0, err
	}
	n, err := t.Wait(ctx)
	if in {
		copy(data, buf[controlSetupSize:controlSetupSize+n])
	}
	return n, err
}

// BulkTransfer performs a synchronous bulk transfer on the given endpoint and
// returns the number of bytes transferred. Cancelling ctx, or its deadline
// passing, ends the transfer with ctx.Err() once the kernel is done with data;
// Close ends it with ErrHandleClosed. With neither it blocks until the transfer
// completes.
func (h *DeviceHandle) BulkTransfer(ctx context.Context, endpoint int, dir Direction, data []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	// A bulk URB on an interrupt endpoint is submitted by the kernel as an
	// interrupt URB, so this serves InterruptTransfer too.
	t, err := h.submit(usbfs.URBTypeBulk, endpoint, dir, 0, data, nil)
	if err != nil {
		return 0, err
	}
	return t.Wait(ctx)
}

// InterruptTransfer performs a synchronous interrupt transfer on the given
// endpoint and returns the number of bytes transferred, with the same
// cancellation behavior as BulkTransfer.
func (h *DeviceHandle) InterruptTransfer(ctx context.Context, endpoint int, dir Direction, data []byte) (int, error) {
	return h.BulkTransfer(ctx, endpoint, dir, data)
}

// useFD runs fn, which issues an ioctl on the device fd outside mu, under a
// read lock on fdMu. It returns ErrHandleClosed once Close has closed the fd.
func (h *DeviceHandle) useFD(fn func() error) error {
	h.fdMu.RLock()
	defer h.fdMu.RUnlock()
	if h.fdClosed {
		return ErrHandleClosed
	}
	return fn()
}

// ClearHalt clears a halt condition on a stalled endpoint.
func (h *DeviceHandle) ClearHalt(ctx context.Context, endpoint int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	return h.desc.ClearHalt(ctx, endpoint)
}

// ResetEndpoint resets an endpoint's data toggle without issuing a device
// request.
func (h *DeviceHandle) ResetEndpoint(ctx context.Context, endpoint int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	return h.desc.ResetEndpoint(ctx, endpoint)
}

// AllocDMABuffer allocates a length-byte transfer buffer of kernel memory. Where
// the host controller supports it, the kernel transfers directly into such a
// buffer rather than through an internal copy. Pass it as the data argument to
// the transfer methods and release it with FreeDMABuffer; the garbage collector
// will not.
//
// An error means the kernel cannot provide such memory. Fall back to an ordinary
// make([]byte, length), which still works.
func (h *DeviceHandle) AllocDMABuffer(length int) ([]byte, error) {
	if length <= 0 {
		return nil, errors.New("usb: DMA buffer length must be positive")
	}
	var b []byte
	err := h.useFD(func() error {
		var err error
		b, err = h.desc.MmapBuffer(length)
		return err
	})
	return b, err
}

// FreeDMABuffer releases a buffer obtained from AllocDMABuffer. Pass it exactly
// as returned, not a sub-slice, and only once no transfer is using it. It may be
// called after Close.
func (h *DeviceHandle) FreeDMABuffer(b []byte) error {
	return h.desc.MunmapBuffer(b)
}

// Close releases every interface the handle claimed, reattaches every kernel
// driver it detached, and closes the device. Transfers still in flight complete
// with ErrHandleClosed. It is idempotent and best-effort: it continues past
// errors, always closes the device, and joins the errors. Release and reattach
// failures caused by the device having been unplugged are not errors.
func (h *DeviceHandle) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil
	}
	h.closed = true
	h.closing.Store(true)

	// Reject new async submits; the Close below drains and completes the
	// in-flight ones.
	h.amu.Lock()
	h.asyncClosed = true
	h.amu.Unlock()

	var errs []error
	// Release before reattach so the kernel driver is free to rebind.
	for ifaceNum := range h.claimed {
		if err := h.desc.ReleaseInterface(context.Background(), ifaceNum); err != nil && !errors.Is(err, ErrNoDevice) {
			errs = append(errs, fmt.Errorf("usb: failed to release interface %d: %w", ifaceNum, err))
			continue
		}
		delete(h.claimed, ifaceNum)
	}
	for ifaceNum := range h.detached {
		if err := h.desc.AttachKernelDriver(context.Background(), ifaceNum); err != nil && !errors.Is(err, ErrNoDevice) {
			errs = append(errs, fmt.Errorf("usb: failed to reattach kernel driver for interface %d: %w", ifaceNum, err))
			continue
		}
		delete(h.detached, ifaceNum)
	}
	// Wait for the fd's users outside mu, such as a Cancel issuing
	// DISCARDURB, and keep new ones out before the fd number can be reused.
	// Closing the device also completes every transfer still in flight.
	h.fdMu.Lock()
	h.fdClosed = true
	err := h.desc.Close()
	h.fdMu.Unlock()
	if err != nil {
		errs = append(errs, fmt.Errorf("usb: failed to close device: %w", err))
	}
	return errors.Join(errs...)
}
