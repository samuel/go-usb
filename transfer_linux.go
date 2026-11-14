package usb

import (
	"context"
	"errors"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
	"samuelks.com/usb/internal/usbfs"
)

// controlSetupSize is the size of a control transfer's setup packet, which
// leads a control URB's buffer.
const controlSetupSize = 8

// reqGetConfiguration is the standard GET_CONFIGURATION request (bRequest).
const reqGetConfiguration = 0x08

// completer receives a reaped URB. It is implemented by Transfer and
// IsoTransfer.
type completer interface {
	complete(u *usbfs.URB)
}

// baseTransfer holds the completion state shared by Transfer and IsoTransfer.
type baseTransfer struct {
	handle *DeviceHandle
	urb    *usbfs.URB // kept alive while in flight
	done   chan struct{}

	mu        sync.Mutex
	completed bool
	status    TransferStatus
	err       error
}

// Done is closed when the transfer completes, whether successfully, with an
// error, or after cancellation.
func (t *baseTransfer) Done() <-chan struct{} {
	return t.done
}

// Status returns the completion status, TransferPending until Done is closed.
func (t *baseTransfer) Status() TransferStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status
}

// Cancel requests cancellation of an in-flight transfer. It returns once the
// request is issued; the transfer then completes with TransferCancelled and Done
// is closed. Cancelling a completed transfer does nothing.
func (t *baseTransfer) Cancel() error {
	err := t.handle.useFD(func() error {
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.completed || t.urb == nil {
			return nil
		}
		return t.handle.desc.DiscardURB(t.urb)
	})
	if errors.Is(err, ErrHandleClosed) {
		return nil // Close has already completed the transfer
	}
	return err
}

// waitDone blocks until the transfer completes, returning its error. If ctx is
// cancelled first it cancels the transfer and waits for it to finish, so the
// kernel is done with the buffer, before returning ctx.Err().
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
		status, err := t.status, t.err
		t.mu.Unlock()
		// Return the context error only if the cancel took effect; a transfer
		// that finished first, successfully or not, reports its own result.
		if status == TransferCancelled {
			return ctx.Err()
		}
		return err
	}
}

// Transfer is an in-flight or completed asynchronous bulk or interrupt transfer.
// Obtain one from DeviceHandle.SubmitBulk or SubmitInterrupt, then await it with
// Wait, or select on Done and read Result.
type Transfer struct {
	baseTransfer
	buf []byte // kept alive while in flight; IN data lands here
	n   int
}

// SubmitBulk submits an asynchronous bulk transfer on the given endpoint. For IN
// transfers the data lands in buf. Do not touch buf until the transfer
// completes.
func (h *DeviceHandle) SubmitBulk(endpoint int, dir Direction, buf []byte, opts ...SubmitOption) (*Transfer, error) {
	return h.submit(usbfs.URBTypeBulk, endpoint, dir, 0, buf, opts)
}

// SubmitInterrupt submits an asynchronous interrupt transfer on the given
// endpoint. For IN transfers the data lands in buf. Do not touch buf until the
// transfer completes.
func (h *DeviceHandle) SubmitInterrupt(endpoint int, dir Direction, buf []byte, opts ...SubmitOption) (*Transfer, error) {
	return h.submit(usbfs.URBTypeInterrupt, endpoint, dir, 0, buf, opts)
}

// submit builds a bulk or interrupt URB and registers it. numberOfPackets
// carries the stream id for SubmitBulkStream and is 0 otherwise.
func (h *DeviceHandle) submit(urbType byte, endpoint int, dir Direction, numberOfPackets int32, buf []byte, opts []SubmitOption) (*Transfer, error) {
	addr, err := endpointAddress(endpoint, dir)
	if err != nil {
		return nil, err
	}
	if err := checkTransferLength(len(buf)); err != nil {
		return nil, err
	}
	var flags uint32
	if submitOptions(opts).shortNotOK {
		// The kernel applies it to IN URBs only, completing a short one with
		// -EREMOTEIO.
		flags |= usbfs.URBShortNotOK
	}
	return h.submitBuffer(urbType, addr, flags, numberOfPackets, buf)
}

// submitBuffer builds a URB of urbType for the validated endpoint address over
// buf and registers it.
//
// The kernel keeps the URB's address and buf's after the submit returns, as
// untracked uintptrs, so both must be heap objects that stay referenced until
// the URB is reaped. The Transfer guarantees it: it holds buf and the URB (from
// the pool, so heap-allocated), and the handle's transfer map holds the
// Transfer, which makes buf escape to the heap. Keep that true when changing
// this path; nothing else enforces it.
func (h *DeviceHandle) submitBuffer(urbType byte, addr uint8, flags uint32, numberOfPackets int32, buf []byte) (*Transfer, error) {
	var bufPtr uintptr
	if len(buf) != 0 {
		bufPtr = uintptr(unsafe.Pointer(&buf[0]))
	}
	urb := h.getURB()
	urb.Type = urbType
	urb.Endpoint = addr
	urb.Flags = flags
	urb.Buffer = bufPtr
	urb.BufferLength = int32(len(buf))
	urb.NumberOfPackets = numberOfPackets
	t := &Transfer{
		baseTransfer: baseTransfer{handle: h, urb: urb, done: make(chan struct{})},
		buf:          buf,
	}
	if err := h.register(t, urb); err != nil {
		h.putURB(urb)
		return nil, err
	}
	return t, nil
}

// getURB returns a zeroed URB from the per-handle pool, allocating only when the
// pool is empty. It is paired with putURB, called from complete once the kernel
// has reaped the URB, or right away when the submit fails.
func (h *DeviceHandle) getURB() *usbfs.URB {
	if v := h.urbPool.Get(); v != nil {
		u := v.(*usbfs.URB)
		*u = usbfs.URB{}
		return u
	}
	return &usbfs.URB{}
}

func (h *DeviceHandle) putURB(u *usbfs.URB) {
	if u != nil {
		h.urbPool.Put(u)
	}
}

// register assigns an id, stores the completer, lazily starts the event loop and
// submits the URB, unregistering it on failure. It holds amu across the submit so
// a completion can only be dispatched once the transfer is in the map.
func (h *DeviceHandle) register(c completer, urb *usbfs.URB) error {
	h.amu.Lock()
	defer h.amu.Unlock()
	if h.asyncClosed {
		return ErrHandleClosed
	}
	if !h.asyncStarted {
		if err := h.desc.StartAsync(h.onComplete); err != nil {
			return err
		}
		h.asyncStarted = true
	}
	id := h.newID()
	urb.UserContext = id
	h.transfers[id] = c
	if err := h.desc.SubmitURB(urb); err != nil {
		delete(h.transfers, id)
		return err
	}
	return nil
}

// newID returns an unused transfer id. Ids travel in URB.UserContext, a
// uintptr, so they wrap after 2^32 submits on 32-bit hosts; 0 is skipped as the
// zero value of a fresh URB, and so is any id still in flight. Callers hold amu.
func (h *DeviceHandle) newID() uintptr {
	for {
		h.nextID++
		if _, busy := h.transfers[h.nextID]; h.nextID != 0 && !busy {
			return h.nextID
		}
	}
}

// onComplete dispatches a reaped URB to its transfer. It runs on the poller
// goroutine.
func (h *DeviceHandle) onComplete(u *usbfs.URB) {
	id := u.UserContext
	h.amu.Lock()
	c := h.transfers[id]
	delete(h.transfers, id)
	h.amu.Unlock()
	if c != nil {
		c.complete(u)
	}
}

// statusFromURB maps a kernel URB status, 0 or a negative errno, to a
// TransferStatus.
func statusFromURB(status int32) TransferStatus {
	switch {
	case status == 0:
		return TransferCompleted
	case status == -int32(unix.EPIPE):
		return TransferStall
	case status == -int32(unix.ECONNRESET), status == -int32(unix.ENOENT):
		return TransferCancelled
	case status == -int32(unix.ESHUTDOWN), status == -int32(unix.ENODEV):
		return TransferNoDevice
	case status == -int32(unix.EOVERFLOW):
		return TransferOverflow
	case status == -int32(unix.EREMOTEIO): // short read under URBShortNotOK
		return TransferShort
	default:
		return TransferError
	}
}

// urbResult maps a kernel URB status to the transfer's status and error. A
// transfer killed by Close, which the kernel may report as a disconnect when
// releasing its interface kills it, is cancelled with ErrHandleClosed.
func (h *DeviceHandle) urbResult(urbStatus int32) (TransferStatus, error) {
	status := statusFromURB(urbStatus)
	closing := h.closing.Load()
	if closing && status == TransferNoDevice {
		status = TransferCancelled
	}
	var cause error
	if urbStatus != 0 {
		cause = unix.Errno(-urbStatus)
	}
	return status, statusError(status, closing, cause)
}

// complete records the result, returns the URB to the pool, and closes Done.
// Cancel checks completed under t.mu, so it never discards a recycled URB.
func (t *Transfer) complete(u *usbfs.URB) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.completed {
		return
	}
	t.completed = true
	t.n = int(u.ActualLength)
	t.status, t.err = t.handle.urbResult(u.Status)
	t.handle.putURB(t.urb)
	t.urb = nil
	close(t.done)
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
	n := t.n
	t.mu.Unlock()
	return n, err
}
