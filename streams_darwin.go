package usb

import (
	"errors"
	"fmt"

	"samuelks.com/usb/internal/iokit"
)

// AllocStreams allocates up to numStreams USB 3.0 bulk streams on the given
// endpoint addresses and returns the number actually allocated, which may be
// fewer than requested. The endpoints' interfaces must already be claimed.
func (h *DeviceHandle) AllocStreams(numStreams int, endpoints []int) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return 0, ErrHandleClosed
	}
	if numStreams <= 0 {
		return 0, fmt.Errorf("usb: invalid stream count %d", numStreams)
	}
	allocated := numStreams
	// Endpoints already given streams, freed again if a later one fails so a
	// failed call leaves no endpoint half-configured.
	type configured struct {
		in   *iokit.Interface
		addr uint8
	}
	var done []configured
	fail := func(err error) (int, error) {
		for _, c := range done {
			_ = c.in.CreateStreams(c.addr, 0) // best-effort rollback; err is what matters
		}
		return 0, err
	}
	for _, ep := range endpoints {
		addr := uint8(ep)
		in, err := h.ifaceForEndpoint(addr)
		if err != nil {
			return fail(err)
		}
		maxStreams, err := in.SupportsStreams(addr)
		if err != nil {
			return fail(err)
		}
		if maxStreams == 0 {
			return fail(fmt.Errorf("usb: endpoint %#x does not support bulk streams", addr))
		}
		if err := in.CreateStreams(addr, min(uint32(numStreams), maxStreams)); err != nil {
			return fail(err)
		}
		done = append(done, configured{in, addr})
		got, err := in.ConfiguredStreams(addr)
		if err != nil {
			return fail(err)
		}
		allocated = min(allocated, int(got))
	}
	return allocated, nil
}

// FreeStreams releases the bulk streams allocated on the given endpoints.
func (h *DeviceHandle) FreeStreams(endpoints []int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	var errs []error
	for _, ep := range endpoints {
		addr := uint8(ep)
		in, err := h.ifaceForEndpoint(addr)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := in.CreateStreams(addr, 0); err != nil {
			errs = append(errs, fmt.Errorf("usb: free streams on endpoint %#x: %w", addr, err))
		}
	}
	return errors.Join(errs...)
}

// SubmitBulkStream submits an asynchronous bulk transfer on a specific stream of
// an endpoint. The stream must have been allocated with AllocStreams.
func (h *DeviceHandle) SubmitBulkStream(endpoint int, dir Direction, streamID uint32, buf []byte) (*Transfer, error) {
	addr, err := endpointAddress(endpoint, dir)
	if err != nil {
		return nil, err
	}
	if err := checkTransferLength(len(buf)); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, ErrHandleClosed
	}
	in, err := h.ifaceForEndpoint(addr)
	if err != nil {
		return nil, err
	}
	if err := h.idev.EnsureInterfaceAsync(in); err != nil {
		return nil, err
	}

	t := &Transfer{h: h, iface: in, endpoint: addr, buf: buf, isStream: true, streamID: streamID, done: make(chan struct{})}
	h.amu.Lock()
	h.inflight[t] = struct{}{}
	h.amu.Unlock()

	done := func(result uint32, n int) { t.complete(result, n) }
	if dir == DirectionIn {
		t.cid, err = in.SubmitStreamRead(addr, streamID, buf, done)
	} else {
		t.cid, err = in.SubmitStreamWrite(addr, streamID, buf, done)
	}
	if err != nil {
		h.amu.Lock()
		delete(h.inflight, t)
		h.amu.Unlock()
		return nil, err
	}
	return t, nil
}
