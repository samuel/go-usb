package usb

import (
	"errors"
	"fmt"

	"samuelks.com/usb/internal/ugen"
)

// streamsEnabled is a variable so tests can substitute a fake.
var streamsEnabled = ugen.StreamsEnabled

// AllocStreams makes up to numStreams USB 3.0 bulk streams available on the
// given endpoint addresses and returns the number available, which may be fewer
// than requested. The endpoints' interfaces must already be claimed.
//
// The kernel's support for streams is off by default, and AllocStreams then
// returns an error wrapping ErrUnsupported. Setting the hw.usb.xhci.streams
// sysctl to 1 turns it on for endpoints configured from then on: those of a
// device attached, or an alternate setting selected, afterwards. Such an endpoint
// always has 7 streams, so AllocStreams only checks and records the request.
func (h *DeviceHandle) AllocStreams(numStreams int, endpoints []int) (int, error) {
	if numStreams <= 0 {
		return 0, fmt.Errorf("usb: invalid stream count %d", numStreams)
	}
	if len(endpoints) == 0 {
		return 0, errors.New("usb: no endpoints to allocate streams on")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return 0, ErrHandleClosed
	}
	if !streamsEnabled() {
		return 0, fmt.Errorf("usb: bulk streams are off; set the hw.usb.xhci.streams sysctl to 1: %w", ErrUnsupported)
	}
	n := min(numStreams, ugen.MaxStreams)
	for _, endpoint := range endpoints {
		if endpoint < 0 || endpoint > 0xff {
			return 0, fmt.Errorf("usb: invalid endpoint %#x", endpoint)
		}
		_, ep, err := h.interfaceForEndpoint(uint8(endpoint))
		if err != nil {
			return 0, err
		}
		// bmAttributes bits 0-4 of a bulk endpoint's companion hold the
		// exponent of its stream count.
		if ep.Attributes&0x03 != endpointBulk || ep.Companion == nil || ep.Companion.Attributes&0x1f == 0 {
			return 0, fmt.Errorf("usb: endpoint %#x does not support bulk streams", endpoint)
		}
		n = min(n, 1<<(ep.Companion.Attributes&0x1f))
	}
	for _, endpoint := range endpoints {
		h.streams[uint8(endpoint)] = n
	}
	return n, nil
}

// FreeStreams releases the bulk streams allocated on the given endpoints,
// cancelling the transfers in flight on those endpoints.
func (h *DeviceHandle) FreeStreams(endpoints []int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHandleClosed
	}
	var errs []error
	var eps []uint8
	for _, endpoint := range endpoints {
		if _, ok := h.streams[uint8(endpoint)]; !ok || endpoint < 0 || endpoint > 0xff {
			errs = append(errs, fmt.Errorf("usb: endpoint %#x has no streams allocated", endpoint))
			continue
		}
		delete(h.streams, uint8(endpoint))
		eps = append(eps, uint8(endpoint))
	}
	if len(eps) != 0 {
		h.desc.StopEndpoints(eps)
	}
	return errors.Join(errs...)
}

// SubmitBulkStream submits an asynchronous bulk transfer on a specific stream of
// an endpoint. The stream must have been allocated with AllocStreams.
func (h *DeviceHandle) SubmitBulkStream(endpoint int, dir Direction, streamID uint32, buf []byte) (*Transfer, error) {
	if streamID == 0 {
		return nil, errors.New("usb: stream 0 is reserved")
	}
	return h.submitData(endpoint, dir, streamID, buf, nil)
}
