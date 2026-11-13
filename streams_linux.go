package usb

import "samuelks.com/usb/internal/usbfs"

// AllocStreams allocates up to numStreams USB 3.0 bulk streams on the given
// endpoint addresses and returns the number actually allocated, which may be
// fewer than requested.
func (h *DeviceHandle) AllocStreams(numStreams int, endpoints []int) (int, error) {
	var n int
	err := h.useFD(func() error {
		var err error
		n, err = h.desc.AllocStreams(uint32(numStreams), endpointBytes(endpoints))
		return err
	})
	return n, err
}

// FreeStreams releases the bulk streams allocated on the given endpoints.
func (h *DeviceHandle) FreeStreams(endpoints []int) error {
	return h.useFD(func() error { return h.desc.FreeStreams(endpointBytes(endpoints)) })
}

// SubmitBulkStream submits an asynchronous bulk transfer on a specific stream of
// an endpoint. The stream must have been allocated with AllocStreams.
func (h *DeviceHandle) SubmitBulkStream(endpoint int, dir Direction, streamID uint32, buf []byte) (*Transfer, error) {
	return h.submit(usbfs.URBTypeBulk, endpoint, dir, int32(streamID), buf, nil)
}

func endpointBytes(endpoints []int) []byte {
	b := make([]byte, len(endpoints))
	for i, e := range endpoints {
		b[i] = byte(e)
	}
	return b
}
