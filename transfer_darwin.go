package usb

import (
	"context"
	"sync"

	"samuelks.com/usb/internal/iokit"
)

// IOReturn codes an async completion may report.
const (
	krSuccess       = 0x00000000
	krAborted       = 0xe00002eb // kIOReturnAborted
	krNoDeviceR     = 0xe00002c0 // kIOReturnNoDevice
	krNotResponding = 0xe00002ed // kIOReturnNotResponding
	krPipeStalled   = 0xe0004061 // kIOUSBPipeStalled
	krOverrun       = 0xe0004060 // kIOReturnOverrun; more data than the buffer holds
	krUnderrun      = 0xe0004063 // kIOUSBUnderrun; a short read, treated as success
)

// Transfer is an in-flight or completed asynchronous bulk or interrupt transfer.
// Obtain one from DeviceHandle.SubmitBulk or SubmitInterrupt, then await it with
// Wait, or select on Done and read Result.
type Transfer struct {
	h        *DeviceHandle
	iface    *iokit.Interface
	endpoint uint8
	buf      []byte // kept alive while in flight; IN data lands here
	isStream bool   // submitted by SubmitBulkStream

	done chan struct{}

	mu        sync.Mutex
	completed bool
	n         int
	status    TransferStatus
	err       error
}

// failOnClose force-completes the transfer as cancelled when the handle is
// closed and no real completion can arrive.
func (t *Transfer) failOnClose() { t.complete(krAborted, 0) }

// SubmitBulk submits an asynchronous bulk transfer on the given endpoint of a
// claimed interface. For IN transfers the data lands in buf. Do not touch buf
// until the transfer completes.
func (h *DeviceHandle) SubmitBulk(endpoint int, dir Direction, buf []byte) (*Transfer, error) {
	return h.submitAsync(endpoint, dir, buf)
}

// SubmitInterrupt submits an asynchronous interrupt transfer on the given
// endpoint of a claimed interface. For IN transfers the data lands in buf. Do not
// touch buf until the transfer completes.
func (h *DeviceHandle) SubmitInterrupt(endpoint int, dir Direction, buf []byte) (*Transfer, error) {
	return h.submitAsync(endpoint, dir, buf)
}

func (h *DeviceHandle) submitAsync(endpoint int, dir Direction, buf []byte) (*Transfer, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, ErrHandleClosed
	}
	addr := uint8(endpoint) | uint8(dir)
	in, err := h.ifaceForEndpoint(addr)
	if err != nil {
		return nil, err
	}
	// Ensure the run loop is started and carries the interface's async source.
	if err := h.idev.EnsureInterfaceAsync(in); err != nil {
		return nil, err
	}

	t := &Transfer{h: h, iface: in, endpoint: addr, buf: buf, done: make(chan struct{})}
	h.amu.Lock()
	h.inflight[t] = struct{}{}
	h.amu.Unlock()

	cb := func(result uint32, n int) { t.complete(result, n) }
	if dir == DirectionIn {
		err = in.SubmitRead(addr, buf, cb)
	} else {
		err = in.SubmitWrite(addr, buf, cb)
	}
	if err != nil {
		h.amu.Lock()
		delete(h.inflight, t)
		h.amu.Unlock()
		return nil, err
	}
	return t, nil
}

// complete records the result and closes Done. It is idempotent: a natural
// completion can race a Close-time abort, and only the first call wins.
func (t *Transfer) complete(result uint32, n int) {
	t.mu.Lock()
	if t.completed {
		t.mu.Unlock()
		return
	}
	t.completed = true
	t.n = n
	t.status = statusFromIOReturn(result)
	t.err = statusError(t.status)
	close(t.done)
	t.mu.Unlock()

	t.h.amu.Lock()
	delete(t.h.inflight, t)
	t.h.amu.Unlock()
}

// statusFromIOReturn maps an IOKit completion code to a TransferStatus.
func statusFromIOReturn(result uint32) TransferStatus {
	switch result {
	case krSuccess, krUnderrun:
		return TransferCompleted
	case krAborted:
		return TransferCancelled
	case krPipeStalled:
		return TransferStall
	case krNoDeviceR, krNotResponding:
		return TransferNoDevice
	case krOverrun:
		return TransferOverflow
	default:
		return TransferError
	}
}

// Done is closed when the transfer completes, whether successfully, with an
// error, or after cancellation.
func (t *Transfer) Done() <-chan struct{} { return t.done }

// Status returns the completion status. It is valid only after Done is closed.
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
// that endpoint, not only this one.
func (t *Transfer) Cancel() error {
	t.mu.Lock()
	done := t.completed
	t.mu.Unlock()
	if done {
		return nil
	}
	if t.isStream {
		return t.iface.AbortStreams(t.endpoint)
	}
	return t.iface.AbortPipe(t.endpoint)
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
