package usb

import (
	"context"
	"sync"

	"samuelks.com/usb/internal/iokit"
)

// Transfer is an in-flight or completed asynchronous bulk or interrupt transfer.
// Obtain one from DeviceHandle.SubmitBulk or SubmitInterrupt, then await it with
// Wait, or select on Done and read Result.
type Transfer struct {
	h        *DeviceHandle
	iface    ioInterface // nil for a control transfer
	endpoint uint8
	buf      []byte             // kept alive while in flight; IN data lands here
	isStream bool               // submitted by SubmitBulkStream
	streamID uint32             // the stream, when isStream
	cid      iokit.CompletionID // h.mu guards it
	// shortNotOK fails an IN transfer that fills less than buf, emulating the
	// Linux URB flag.
	shortNotOK bool

	done chan struct{}

	mu        sync.Mutex
	completed bool
	n         int
	status    TransferStatus
	err       error
}

func (t *Transfer) owner() ioInterface { return t.iface }

func (t *Transfer) abort() error {
	if t.iface == nil {
		return t.h.idev.AbortControl()
	}
	if t.isStream {
		return t.iface.AbortStreams(t.endpoint, t.streamID)
	}
	return t.iface.AbortPipe(t.endpoint)
}

func (t *Transfer) failOnClose() {
	t.cid.Forget()
	t.complete(iokit.ReturnAborted, 0)
}

// SubmitBulk submits an asynchronous bulk transfer on the given endpoint of a
// claimed interface. For IN transfers the data lands in buf. Do not touch buf
// until the transfer completes.
func (h *DeviceHandle) SubmitBulk(endpoint int, dir Direction, buf []byte, opts ...SubmitOption) (*Transfer, error) {
	return h.submitAsync(endpoint, dir, buf, opts)
}

// SubmitInterrupt submits an asynchronous interrupt transfer on the given
// endpoint of a claimed interface. For IN transfers the data lands in buf. Do not
// touch buf until the transfer completes.
func (h *DeviceHandle) SubmitInterrupt(endpoint int, dir Direction, buf []byte, opts ...SubmitOption) (*Transfer, error) {
	return h.submitAsync(endpoint, dir, buf, opts)
}

func (h *DeviceHandle) submitAsync(endpoint int, dir Direction, buf []byte, opts []SubmitOption) (*Transfer, error) {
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
	// Ensure the run loop is started and carries the interface's async source.
	if err := h.idev.EnsureInterfaceAsync(in); err != nil {
		return nil, err
	}

	t := &Transfer{
		h: h, iface: in, endpoint: addr, buf: buf, done: make(chan struct{}),
		shortNotOK: dir == DirectionIn && submitOptions(opts).shortNotOK,
	}
	h.amu.Lock()
	h.inflight[t] = struct{}{}
	h.amu.Unlock()

	cb := func(result uint32, n int) { t.complete(result, n) }
	if dir == DirectionIn {
		t.cid, err = in.SubmitRead(addr, buf, cb)
	} else {
		t.cid, err = in.SubmitWrite(addr, buf, cb)
	}
	if err != nil {
		h.amu.Lock()
		delete(h.inflight, t)
		h.amu.Unlock()
		return nil, err
	}
	return t, nil
}

// complete records the result and closes Done. It is idempotent: a late IOKit
// completion can race teardown's force-completion (failOnClose), and only the
// first call wins.
func (t *Transfer) complete(result uint32, n int) {
	t.mu.Lock()
	if t.completed {
		t.mu.Unlock()
		return
	}
	t.completed = true
	t.n = n
	t.status, t.err = t.h.ioResult(result)
	if t.shortNotOK && t.status == TransferCompleted && n < len(t.buf) {
		t.status = TransferShort
		t.err = statusError(TransferShort, false, nil)
	}
	close(t.done)
	t.mu.Unlock()

	t.h.amu.Lock()
	delete(t.h.inflight, t)
	t.h.amu.Unlock()
}

// ioResult maps an IOKit completion code to the transfer's status and error. A
// transfer aborted by Close reports ErrHandleClosed.
func (h *DeviceHandle) ioResult(result uint32) (TransferStatus, error) {
	status := statusFromIOReturn(result)
	var cause error
	if status != TransferCompleted {
		cause = iokit.ReturnError(result)
	}
	return status, statusError(status, h.closing.Load(), cause)
}

// statusFromIOReturn maps an IOKit completion code to a TransferStatus.
func statusFromIOReturn(result uint32) TransferStatus {
	switch result {
	case iokit.ReturnSuccess, iokit.ReturnUnderrun: // underrun is a short read
		return TransferCompleted
	case iokit.ReturnAborted, iokit.USBTransactionReturned:
		return TransferCancelled
	case iokit.USBPipeStalled, iokit.USBHostPipeStalled:
		return TransferStall
	case iokit.ReturnTimeout, iokit.USBTransactionTimeout:
		return TransferTimedOut
	case iokit.ReturnNoDevice, iokit.ReturnNotResponding:
		return TransferNoDevice
	case iokit.ReturnOverrun: // more data than the buffer holds
		return TransferOverflow
	default:
		return TransferError
	}
}

// Done is closed when the transfer completes, whether successfully, with an
// error, or after cancellation.
func (t *Transfer) Done() <-chan struct{} { return t.done }

// Status returns the completion status, TransferPending until Done is closed.
func (t *Transfer) Status() TransferStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status
}

// Result returns the number of bytes transferred and any error. It is valid only
// after Done is closed. For IN transfers the data is in the first n bytes of the
// submitted buffer.
func (t *Transfer) Result() (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.n, t.err
}

// Cancel requests cancellation of an in-flight transfer. It returns once the
// request is issued; the transfer then completes with TransferCancelled and Done
// is closed. Cancelling a completed transfer does nothing.
//
// Cancel aborts the endpoint's pipe, which cancels every transfer in flight on
// that endpoint, not only this one. For a bulk-stream transfer it aborts only
// the transfer's stream.
func (t *Transfer) Cancel() error {
	t.mu.Lock()
	done := t.completed
	t.mu.Unlock()
	if done {
		return nil
	}
	t.h.mu.Lock()
	defer t.h.mu.Unlock()
	// Once the handle closes or the interface is released, teardown has
	// already completed the transfer.
	if !t.h.claimed(t.iface) {
		return nil
	}
	return t.abort()
}

// syncWait waits for a transfer issued by a synchronous call. An IOKit
// timeout, set from the ctx deadline, reports as the deadline itself.
func (t *Transfer) syncWait(ctx context.Context) (int, error) {
	n, err := t.Wait(ctx)
	if t.Status() == TransferTimedOut {
		return n, context.DeadlineExceeded
	}
	return n, err
}

// Wait blocks until the transfer completes and returns its result. If ctx is
// cancelled first, Wait cancels the transfer and waits for it to finish, so the
// kernel is done with the buffer, before returning ctx.Err().
func (t *Transfer) Wait(ctx context.Context) (int, error) {
	select {
	case <-t.done:
		return t.Result()
	case <-ctx.Done():
		_ = t.Cancel()
		<-t.done
		t.mu.Lock()
		status, n := t.status, t.n
		t.mu.Unlock()
		if status == TransferCancelled {
			return n, ctx.Err()
		}
		return t.Result()
	}
}
