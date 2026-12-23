package usb

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"

	"samuelks.com/usb/internal/ugen"
)

// ugenDevice is the subset of *ugen.Device that DeviceHandle depends on, kept
// as an interface so tests can substitute a fake. Only Cancel is called
// without DeviceHandle.mu.
type ugenDevice interface {
	Close() error
	Info() (ugen.DeviceInfo, error)
	Request(requestType, request byte, value, index uint16, data []byte) (int, error)
	InterfaceDriver(iface uint8) (string, error)
	DetachInterfaceDriver(iface uint8) error
	AltSetting(iface uint8) (uint8, error)
	SetAltSetting(iface, alt uint8) error
	SetConfig(index int) error
	Reset() error
	Submit(t *ugen.Transfer) error
	Cancel(t *ugen.Transfer) error
	StopEndpoints(endpoints []uint8)
	StopTransfers()
}

// openDevice opens the device node at path. It is a variable so tests can
// substitute a fake.
var openDevice = func(path string) (ugenDevice, error) {
	d, err := ugen.Open(path, false)
	if err != nil {
		return nil, err
	}
	return d, nil
}

// DeviceHandle is an open handle to a USB device, through which transfers and
// configuration operations are performed. It is safe for concurrent use.
// Transfers run concurrently, honor ctx cancellation, and are ended by Close.
//
// An endpoint argument may be the endpoint number or its full
// bEndpointAddress; an address whose direction bit disagrees with dir is an
// error.
//
// FreeBSD has no notion of a claimed interface. ClaimInterface makes sure no
// kernel driver is attached and is required before using an interface's
// endpoints, but does not keep other processes from using them.
//
// The kernel reports nothing about the data of a transfer that did not succeed.
// A cancelled or failed transfer reports only the 64 KiB pieces finished before
// it ended, which for a smaller transfer is none.
//
// ClaimPort, ReleasePort, DropPrivileges, and the DMA-buffer operations have no
// FreeBSD equivalent and return an error wrapping ErrUnsupported.
type DeviceHandle struct {
	dev        *Device
	autoDetach bool
	rootHub    bool

	// mu serializes everything but waiting for and cancelling transfers.
	mu     sync.Mutex
	desc   ugenDevice
	config *ConfigurationDescriptor // the active one, or nil
	ifaces map[int]*claimedInterface
	// detached holds the interfaces whose driver to reattach on Close.
	detached map[int]struct{}
	streams  map[uint8]int // streams allocated, by endpoint address
	closed   bool

	// closing is set when Close begins, so the transfers it ends report
	// ErrHandleClosed. Completions read it without taking mu, which Close holds.
	closing atomic.Bool
}

// claimedInterface is an interface of the active configuration in use through
// the handle.
type claimedInterface struct {
	index uint8 // position in the configuration, which the kernel goes by
	desc  *ConfigInterface
	alt   *InterfaceDescriptor // current alternate setting
}

// endpoints returns the endpoint addresses of the current alternate setting.
func (in *claimedInterface) endpoints() []uint8 {
	var eps []uint8
	for _, ep := range in.alt.Endpoints {
		eps = append(eps, ep.EndpointAddress)
	}
	return eps
}

// Open opens the device for I/O. The device must have a DevPath, which
// enumeration populates. It needs read and write permission on the device node,
// which by default only root and the operator group have.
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
	h := &DeviceHandle{
		dev:        d,
		autoDetach: cfg.autoDetach,
		desc:       desc,
		ifaces:     map[int]*claimedInterface{},
		detached:   map[int]struct{}{},
		streams:    map[uint8]int{},
	}
	info, err := h.loadConfig()
	if err != nil {
		_ = desc.Close() // the open failed; err is what matters
		return nil, err
	}
	h.rootHub = info.HubIndex == 0
	return h, nil
}

// loadConfig looks up the active configuration and returns the device's
// information. The caller holds h.mu.
func (h *DeviceHandle) loadConfig() (ugen.DeviceInfo, error) {
	info, err := h.desc.Info()
	if err != nil {
		return info, fmt.Errorf("usb: failed to read device information: %w", err)
	}
	h.config, _ = h.dev.ConfigDescriptorByValue(info.ConfigNo)
	return info, nil
}

// Device returns the Device this handle was opened from.
func (h *DeviceHandle) Device() *Device { return h.dev }

// device runs fn with the open device under h.mu.
func (h *DeviceHandle) device(ctx context.Context, fn func(ugenDevice) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	return fn(h.desc)
}

// findInterface returns the position and descriptor of an interface in the
// active configuration. The caller holds h.mu.
func (h *DeviceHandle) findInterface(ifaceNum int) (uint8, *ConfigInterface, error) {
	if h.config != nil {
		for i, ci := range h.config.Interfaces {
			if int(ci.Number()) == ifaceNum {
				return uint8(i), ci, nil
			}
		}
	}
	return 0, nil, fmt.Errorf("usb: the active configuration has no interface %d", ifaceNum)
}

// ClaimInterface prepares an interface so its endpoints can be used. It fails
// with ErrBusy when a kernel driver is attached to the interface, unless the
// handle was opened with WithAutoDetachKernelDriver, which detaches the driver
// first. It does not exclude other processes.
//
// A driver that uses several interfaces, such as uaudio, is reported only on
// the first one, so claiming one of the others does not notice it.
func (h *DeviceHandle) ClaimInterface(ctx context.Context, ifaceNum int) error {
	return h.device(ctx, func(ugenDevice) error { return h.claim(ifaceNum, h.autoDetach) })
}

// claim claims an interface, detaching its driver first if detach is set. The
// caller holds h.mu.
func (h *DeviceHandle) claim(ifaceNum int, detach bool) error {
	if _, ok := h.ifaces[ifaceNum]; ok {
		return nil
	}
	index, ci, err := h.findInterface(ifaceNum)
	if err != nil {
		return err
	}
	driver, err := h.desc.InterfaceDriver(index)
	if err != nil {
		return fmt.Errorf("usb: failed to claim interface %d: %w", ifaceNum, err)
	}
	if driver != "" {
		if !detach {
			return fmt.Errorf("usb: interface %d is in use by kernel driver %s: %w", ifaceNum, driver, ErrBusy)
		}
		if err := h.detach(ifaceNum, index); err != nil {
			return err
		}
	}
	alt, err := h.desc.AltSetting(index)
	if err != nil {
		return fmt.Errorf("usb: failed to claim interface %d: %w", ifaceNum, err)
	}
	if int(alt) >= len(ci.AltSettings) {
		return fmt.Errorf("usb: interface %d has unknown alternate setting index %d", ifaceNum, alt)
	}
	h.ifaces[ifaceNum] = &claimedInterface{index: index, desc: ci, alt: ci.AltSettings[alt]}
	return nil
}

// ReleaseInterface releases a previously claimed interface, cancelling its
// transfers. It does not reattach a kernel driver; AttachKernelDriver and Close
// do.
func (h *DeviceHandle) ReleaseInterface(ctx context.Context, ifaceNum int) error {
	return h.device(ctx, func(ugenDevice) error {
		h.release(ifaceNum)
		return nil
	})
}

// release ends an interface's transfers and forgets the claim. The caller holds
// h.mu.
func (h *DeviceHandle) release(ifaceNum int) {
	in, ok := h.ifaces[ifaceNum]
	if !ok {
		return
	}
	h.stopEndpoints(in)
	delete(h.ifaces, ifaceNum)
}

// stopEndpoints ends the transfers on an interface's endpoints and frees their
// streams. The caller holds h.mu.
func (h *DeviceHandle) stopEndpoints(in *claimedInterface) {
	eps := in.endpoints()
	h.desc.StopEndpoints(eps)
	for _, ep := range eps {
		delete(h.streams, ep)
	}
}

// releaseAll releases every interface and ends every transfer. The caller holds
// h.mu.
func (h *DeviceHandle) releaseAll() {
	for _, n := range slices.Collect(maps.Keys(h.ifaces)) {
		h.release(n)
	}
	h.desc.StopTransfers()
}

// DetachKernelDriverAndClaimInterface detaches the kernel driver attached to an
// interface, if any, and claims the interface. Detaching needs root. Close
// reattaches the driver.
func (h *DeviceHandle) DetachKernelDriverAndClaimInterface(ctx context.Context, ifaceNum int) error {
	return h.device(ctx, func(ugenDevice) error { return h.claim(ifaceNum, true) })
}

// DetachKernelDriver detaches the kernel driver attached to an interface, if
// any. It needs root. Close reattaches the driver.
func (h *DeviceHandle) DetachKernelDriver(ctx context.Context, ifaceNum int) error {
	return h.device(ctx, func(d ugenDevice) error {
		index, _, err := h.findInterface(ifaceNum)
		if err != nil {
			return err
		}
		driver, err := d.InterfaceDriver(index)
		if err != nil {
			return fmt.Errorf("usb: failed to query the driver of interface %d: %w", ifaceNum, err)
		}
		if driver == "" {
			return nil
		}
		return h.detach(ifaceNum, index)
	})
}

// detach detaches the driver attached to an interface and records that Close
// must reattach it. The caller holds h.mu.
func (h *DeviceHandle) detach(ifaceNum int, index uint8) error {
	if err := h.desc.DetachInterfaceDriver(index); err != nil {
		return fmt.Errorf("usb: failed to detach the kernel driver of interface %d: %w", ifaceNum, err)
	}
	h.detached[ifaceNum] = struct{}{}
	return nil
}

// AttachKernelDriver has the kernel attach a driver to an interface that has
// none, which must not be claimed. It fails if no driver matches.
//
// For the configuration's first interface it cancels every transfer in flight
// on the handle, which the kernel requires.
func (h *DeviceHandle) AttachKernelDriver(ctx context.Context, ifaceNum int) error {
	return h.device(ctx, func(ugenDevice) error { return h.attach(ifaceNum) })
}

// attach attaches a driver to an interface. The caller holds h.mu.
func (h *DeviceHandle) attach(ifaceNum int) error {
	if _, ok := h.ifaces[ifaceNum]; ok {
		return fmt.Errorf("usb: interface %d is claimed: %w", ifaceNum, ErrBusy)
	}
	index, _, err := h.findInterface(ifaceNum)
	if err != nil {
		return err
	}
	driver, err := h.desc.InterfaceDriver(index)
	if err == nil && driver == "" {
		// Selecting an alternate setting, even the current one, makes the
		// kernel look for a driver.
		var alt uint8
		if alt, err = h.desc.AltSetting(index); err == nil {
			err = h.selectAlt(index, alt)
		}
		if err == nil {
			driver, err = h.desc.InterfaceDriver(index)
		}
	}
	if err != nil {
		return fmt.Errorf("usb: failed to attach a kernel driver to interface %d: %w", ifaceNum, err)
	}
	if driver == "" {
		return fmt.Errorf("usb: no kernel driver attached to interface %d", ifaceNum)
	}
	delete(h.detached, ifaceNum)
	return nil
}

// selectAlt selects an alternate setting by index. The caller holds h.mu and has
// stopped the interface's transfers.
func (h *DeviceHandle) selectAlt(index, alt uint8) error {
	if index == 0 {
		h.desc.StopTransfers() // see ugen.Device.SetAltSetting
	}
	return h.desc.SetAltSetting(index, alt)
}

// SetInterfaceAltSetting selects an alternate setting for a claimed interface,
// cancelling the interface's transfers. For the configuration's first interface
// it cancels every transfer in flight on the handle, which the kernel requires.
//
// The kernel attaches a matching driver to the interface whenever its setting is
// selected. SetInterfaceAltSetting detaches it again, which needs root.
func (h *DeviceHandle) SetInterfaceAltSetting(ctx context.Context, ifaceNum, altSetting int) error {
	return h.device(ctx, func(d ugenDevice) error {
		in, ok := h.ifaces[ifaceNum]
		if !ok {
			return fmt.Errorf("usb: interface %d is not claimed", ifaceNum)
		}
		altIndex := slices.IndexFunc(in.desc.AltSettings, func(a *InterfaceDescriptor) bool {
			return int(a.AlternateSetting) == altSetting
		})
		if altIndex < 0 {
			return fmt.Errorf("usb: interface %d has no alternate setting %d", ifaceNum, altSetting)
		}
		h.stopEndpoints(in)
		if err := h.selectAlt(in.index, uint8(altIndex)); err != nil {
			return fmt.Errorf("usb: failed to select alternate setting %d of interface %d: %w", altSetting, ifaceNum, err)
		}
		in.alt = in.desc.AltSettings[altIndex]
		driver, err := d.InterfaceDriver(in.index)
		if err != nil {
			return fmt.Errorf("usb: failed to query the driver of interface %d: %w", ifaceNum, err)
		}
		if driver != "" {
			return h.detach(ifaceNum, in.index)
		}
		return nil
	})
}

// ActiveConfiguration returns the device's current bConfigurationValue, or 0 if
// it is not configured.
func (h *DeviceHandle) ActiveConfiguration(ctx context.Context) (int, error) {
	var config int
	err := h.device(ctx, func(d ugenDevice) error {
		info, err := d.Info()
		config = int(info.ConfigNo)
		return err
	})
	return config, err
}

// SetConfiguration selects the active configuration by its bConfigurationValue,
// or none if config is 0. It fails while any interface is claimed, since
// changing the configuration replaces every interface. It cancels control
// transfers in flight, and the kernel attaches drivers to the new interfaces.
func (h *DeviceHandle) SetConfiguration(ctx context.Context, config int) error {
	return h.device(ctx, func(d ugenDevice) error {
		if len(h.ifaces) != 0 {
			return errors.New("usb: release all claimed interfaces before SetConfiguration")
		}
		index := -1
		if config != 0 {
			if desc := h.dev.Descriptor; desc != nil {
				index = slices.IndexFunc(desc.Configurations, func(c *ConfigurationDescriptor) bool {
					return int(c.ConfigurationValue) == config
				})
			}
			if index < 0 {
				return ErrConfigNotFound
			}
		}
		d.StopTransfers()
		clear(h.detached)
		setErr := d.SetConfig(index)
		_, err := h.loadConfig()
		return errors.Join(setErr, err)
	})
}

// Reset resets and re-enumerates the device, and returns once the kernel has it
// back in its first configuration with drivers attached. It needs root. It first
// releases every claimed interface, cancelling all transfers. The handle stays
// usable, but interfaces must be claimed again.
func (h *DeviceHandle) Reset(ctx context.Context) error {
	return h.device(ctx, func(d ugenDevice) error {
		h.releaseAll()
		if err := d.Reset(); err != nil {
			return fmt.Errorf("usb: failed to reset device: %w", err)
		}
		clear(h.detached)
		_, err := h.loadConfig()
		return err
	})
}

// interfaceForEndpoint returns the claimed interface and descriptor of an
// endpoint address. The caller holds h.mu.
func (h *DeviceHandle) interfaceForEndpoint(addr uint8) (*claimedInterface, *EndpointDescriptor, error) {
	for _, in := range h.ifaces {
		for _, ep := range in.alt.Endpoints {
			if ep.EndpointAddress == addr {
				return in, ep, nil
			}
		}
	}
	return nil, nil, fmt.Errorf("usb: no claimed interface has endpoint %#x", addr)
}

// ClearHalt clears a halt condition on an endpoint of a claimed interface, on
// the device and in the kernel. endpoint is the full endpoint address.
func (h *DeviceHandle) ClearHalt(ctx context.Context, endpoint int) error {
	err := h.device(ctx, func(ugenDevice) error {
		if endpoint < 0 || endpoint > 0xff {
			return fmt.Errorf("usb: invalid endpoint %#x", endpoint)
		}
		_, _, err := h.interfaceForEndpoint(uint8(endpoint))
		return err
	})
	if err != nil {
		return err
	}
	// The kernel resets its side of the endpoint when it sees this request.
	const (
		standardEndpointOut = 0x02
		clearFeature        = 0x01
		endpointHalt        = 0
	)
	_, err = h.ControlTransfer(ctx, standardEndpointOut, clearFeature, endpointHalt, uint16(endpoint), nil)
	return err
}

// ResetEndpoint resets an endpoint's data toggle. The kernel cannot do that on
// the host side alone, so it is the same as ClearHalt.
func (h *DeviceHandle) ResetEndpoint(ctx context.Context, endpoint int) error {
	return h.ClearHalt(ctx, endpoint)
}

// Close cancels in-flight transfers, releases every claimed interface,
// reattaches the kernel drivers detached through the handle, and closes the
// device. Every transfer has completed when it returns, those it cancelled with
// ErrHandleClosed. It is idempotent.
func (h *DeviceHandle) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil
	}
	h.closed = true
	h.closing.Store(true)
	h.releaseAll()
	var errs []error
	for _, n := range slices.Sorted(maps.Keys(h.detached)) {
		if err := h.attach(n); err != nil && !errors.Is(err, ErrNoDevice) {
			errs = append(errs, err)
		}
	}
	if err := h.desc.Close(); err != nil {
		errs = append(errs, fmt.Errorf("usb: failed to close device: %w", err))
	}
	return errors.Join(errs...)
}
