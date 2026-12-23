package usb

import (
	"context"
	"fmt"
	"sync"

	"samuelks.com/usb/internal/ugen"
)

// baseTransfer holds the state shared by Transfer and IsoTransfer.
type baseTransfer struct {
	h    *DeviceHandle
	desc ugenDevice
	req  ugen.Transfer // holds the buffers while in flight
	done chan struct{}

	mu     sync.Mutex
	status TransferStatus
	err    error
}

// submit starts the transfer. The caller holds h.mu and has set req's fields
// other than Complete.
func (t *baseTransfer) submit(h *DeviceHandle, complete func(ugen.Result)) error {
	t.h, t.desc = h, h.desc
	t.done = make(chan struct{})
	t.req.Complete = complete
	return h.desc.Submit(&t.req)
}

// finish records the outcome and closes Done. The caller holds t.mu.
func (t *baseTransfer) finish(status TransferStatus, err error) {
	t.status, t.err = status, err
	close(t.done)
}

// Done is closed when the transfer completes, whether successfully, with an
// error, or after cancellation.
func (t *baseTransfer) Done() <-chan struct{} { return t.done }

// Status returns the completion status, TransferPending until Done is closed.
func (t *baseTransfer) Status() TransferStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status
}

// Cancel requests cancellation of an in-flight transfer. It returns once the
// request is issued; the transfer then completes with TransferCancelled and Done
// is closed. Cancelling a completed transfer does nothing.
//
// Cancelling an isochronous transfer can end the endpoint's other isochronous
// transfers in flight, with TransferTimedOut.
func (t *baseTransfer) Cancel() error { return t.desc.Cancel(&t.req) }

// waitDone blocks until the transfer completes, returning its error. If ctx is
// cancelled first it cancels the transfer and waits for it to finish before
// returning ctx.Err().
func (t *baseTransfer) waitDone(ctx context.Context) error {
	select {
	case <-t.done:
		t.mu.Lock()
		defer t.mu.Unlock()
		return t.err
	case <-ctx.Done():
		_ = t.Cancel()
		<-t.done
		t.mu.Lock()
		defer t.mu.Unlock()
		// Return the context error only if the cancel took effect; a transfer
		// that finished first reports its own result.
		if t.status == TransferCancelled {
			return ctx.Err()
		}
		return t.err
	}
}

// Transfer is an in-flight or completed asynchronous bulk or interrupt transfer.
// Obtain one from DeviceHandle.SubmitBulk or SubmitInterrupt, then await it with
// Wait, or select on Done and read Result.
type Transfer struct {
	baseTransfer
	buf        []byte
	shortNotOK bool
	n          int
}

// SubmitBulk submits an asynchronous bulk transfer on the given endpoint of a
// claimed interface. For IN transfers the data lands in buf. Do not touch buf
// until the transfer completes.
func (h *DeviceHandle) SubmitBulk(endpoint int, dir Direction, buf []byte, opts ...SubmitOption) (*Transfer, error) {
	return h.submitData(endpoint, dir, 0, buf, opts)
}

// SubmitInterrupt submits an asynchronous interrupt transfer on the given
// endpoint of a claimed interface. For IN transfers the data lands in buf. Do
// not touch buf until the transfer completes.
func (h *DeviceHandle) SubmitInterrupt(endpoint int, dir Direction, buf []byte, opts ...SubmitOption) (*Transfer, error) {
	return h.submitData(endpoint, dir, 0, buf, opts)
}

// submitData submits a bulk or interrupt transfer, on a stream unless stream
// is 0.
func (h *DeviceHandle) submitData(endpoint int, dir Direction, stream uint32, buf []byte, opts []SubmitOption) (*Transfer, error) {
	addr, err := endpointAddress(endpoint, dir)
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, ErrHandleClosed
	}
	_, ep, err := h.interfaceForEndpoint(addr)
	if err != nil {
		return nil, err
	}
	if typ := ep.Attributes & 0x03; typ != endpointBulk && typ != endpointInterrupt {
		return nil, fmt.Errorf("usb: endpoint %#x is neither bulk nor interrupt", addr)
	}
	if stream != 0 && int64(stream) > int64(h.streams[addr]) {
		return nil, fmt.Errorf("usb: stream %d is not allocated on endpoint %#x", stream, addr)
	}
	t := &Transfer{buf: buf, shortNotOK: dir == DirectionIn && submitOptions(opts).shortNotOK}
	t.req = ugen.Transfer{Endpoint: addr, Stream: uint16(stream), Buffers: [][]byte{buf}}
	if err := t.submit(h, t.complete); err != nil {
		return nil, err
	}
	return t, nil
}

// complete records the result of the transfer. Its data is in the last buffer,
// after a control transfer's setup packet.
func (t *Transfer) complete(r ugen.Result) {
	t.mu.Lock()
	defer t.mu.Unlock()
	status, err := t.h.ugenResult(r)
	if i := len(t.req.Buffers) - 1; i < len(r.Lengths) && t.buf != nil {
		t.n = r.Lengths[i]
	}
	if t.shortNotOK && status == TransferCompleted && t.n < len(t.buf) {
		status = TransferShort
		err = statusError(TransferShort, false, nil)
	}
	t.finish(status, err)
}

// ugenStatusError is the kernel's usb_error_t for a failed transfer.
type ugenStatusError int

func (e ugenStatusError) Error() string { return fmt.Sprintf("usb_error_t %d", int(e)) }

// ugenResult maps a finished transfer to its status and error. A transfer ended
// by Close reports ErrHandleClosed.
func (h *DeviceHandle) ugenResult(r ugen.Result) (TransferStatus, error) {
	closing := h.closing.Load()
	if r.NoDevice && !closing {
		return TransferNoDevice, statusError(TransferNoDevice, false, r.Err)
	}
	if r.Err != nil {
		return TransferError, statusError(TransferError, false, r.Err)
	}
	var status TransferStatus
	switch r.Status {
	case ugen.StatusCompleted:
		return TransferCompleted, nil
	case ugen.StatusCancelled:
		status = TransferCancelled
	case ugen.StatusStalled:
		status = TransferStall
	case ugen.StatusTimeout:
		status = TransferTimedOut
	case ugen.StatusShortXfer:
		status = TransferShort
	default:
		status = TransferError
	}
	return status, statusError(status, closing, ugenStatusError(r.Status))
}

// Result returns the number of bytes transferred and any error. It is valid only
// after Done is closed. For IN transfers the data is in the first n bytes of the
// submitted buffer.
func (t *Transfer) Result() (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.n, t.err
}

// Wait blocks until the transfer completes and returns its result. If ctx is
// cancelled first, Wait cancels the transfer and waits for it to finish, so the
// kernel is done with the buffer, before returning ctx.Err().
func (t *Transfer) Wait(ctx context.Context) (int, error) {
	err := t.waitDone(ctx)
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.n, err
}

// ControlTransfer performs a synchronous control transfer on endpoint zero and
// returns the number of bytes transferred. Cancelling ctx, or its deadline
// passing, cancels the transfer and returns ctx.Err(); Close also ends it. With
// no deadline it waits as long as the device takes.
//
// The kernel lets only root send SET_ADDRESS, SET_CONFIGURATION, and
// SET_INTERFACE requests; use SetConfiguration and SetInterfaceAltSetting.
func (h *DeviceHandle) ControlTransfer(ctx context.Context, requestType, request byte, value, index uint16, data []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(data) > maxControlData {
		return 0, fmt.Errorf("usb: control data length %d exceeds wLength max %d", len(data), maxControlData)
	}
	t := &Transfer{}
	setup := ugen.SetupPacket(requestType, request, value, index, uint16(len(data)))
	t.req.Buffers = [][]byte{setup[:]}
	if len(data) != 0 {
		t.buf = data
		t.req.Buffers = append(t.req.Buffers, data)
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return 0, ErrHandleClosed
	}
	if h.rootHub {
		// The kernel answers for a root hub itself, and only synchronously.
		defer h.mu.Unlock()
		return h.desc.Request(requestType, request, value, index, data)
	}
	err := t.submit(h, t.complete)
	h.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return t.Wait(ctx)
}

// BulkTransfer performs a synchronous bulk transfer on the given endpoint of a
// claimed interface and returns the number of bytes transferred. Cancelling ctx,
// or its deadline passing, cancels the transfer and returns ctx.Err(); Close
// also ends it. With no deadline it waits until the transfer completes.
func (h *DeviceHandle) BulkTransfer(ctx context.Context, endpoint int, dir Direction, data []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	t, err := h.submitData(endpoint, dir, 0, data, nil)
	if err != nil {
		return 0, err
	}
	return t.Wait(ctx)
}

// InterruptTransfer performs a synchronous interrupt transfer on the given
// endpoint of a claimed interface and returns the number of bytes transferred,
// with the same cancellation behavior as BulkTransfer.
func (h *DeviceHandle) InterruptTransfer(ctx context.Context, endpoint int, dir Direction, data []byte) (int, error) {
	return h.BulkTransfer(ctx, endpoint, dir, data)
}
