package usb

import (
	"context"
	"math"
	"slices"
	"sync"

	"samuelks.com/usb/internal/iokit"
)

// isoFrameLatency is how many frames into the future an isochronous transfer is
// scheduled, giving the controller time to queue it before the start frame.
const isoFrameLatency = 4

// IsoTransfer is an in-flight or completed asynchronous isochronous transfer.
// Obtain one from DeviceHandle.SubmitIso, await it with Wait or Done, then read
// per-packet results with Packets and per-packet data with PacketBuffer.
type IsoTransfer struct {
	h        *DeviceHandle
	iface    ioInterface
	endpoint uint8
	dataBuf  []byte             // kept alive while in flight; IN data lands here
	cid      iokit.CompletionID // h.mu guards it

	done chan struct{}

	mu        sync.Mutex
	completed bool
	status    TransferStatus
	err       error
	packets   []IsoPacket
}

// failOnClose force-completes the transfer as cancelled after teardown has
// closed its interface, forgetting its IOKit completion. It does nothing if the
// transfer already completed.
func (t *IsoTransfer) failOnClose() {
	t.cid.Forget()
	t.complete(iokit.ReturnAborted, nil)
}

func (t *IsoTransfer) owner() ioInterface { return t.iface }

func (t *IsoTransfer) abort() error { return t.iface.AbortPipe(t.endpoint) }

// SubmitIso submits an asynchronous isochronous transfer on the given endpoint.
// All packets share buf, laid out back to back at the requested packetLengths,
// whose sum must not exceed len(buf).
func (h *DeviceHandle) SubmitIso(endpoint int, dir Direction, buf []byte, packetLengths []int) (*IsoTransfer, error) {
	addr, err := endpointAddress(endpoint, dir)
	if err != nil {
		return nil, err
	}
	// IOUSBIsocFrame carries each packet's requested length in a 16-bit field.
	if _, err := isoTotal(buf, packetLengths, math.MaxUint16); err != nil {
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
	frame, err := in.BusFrameNumber()
	if err != nil {
		return nil, err
	}

	t := &IsoTransfer{
		h:        h,
		iface:    in,
		endpoint: addr,
		dataBuf:  buf,
		done:     make(chan struct{}),
		packets:  make([]IsoPacket, len(packetLengths)),
	}
	for i, l := range packetLengths {
		t.packets[i].Length = l
	}
	h.amu.Lock()
	h.inflight[t] = struct{}{}
	h.amu.Unlock()

	done := func(result uint32, packets []iokit.IsoResult) { t.complete(result, packets) }
	if t.cid, err = in.SubmitIsoch(addr, buf, frame+isoFrameLatency, packetLengths, done); err != nil {
		h.amu.Lock()
		delete(h.inflight, t)
		h.amu.Unlock()
		return nil, err
	}
	return t, nil
}

// complete fills in the per-packet results and closes Done. It is idempotent.
func (t *IsoTransfer) complete(result uint32, packets []iokit.IsoResult) {
	t.mu.Lock()
	if t.completed {
		t.mu.Unlock()
		return
	}
	t.completed = true
	for i := range t.packets {
		if i < len(packets) {
			t.packets[i].ActualLength = packets[i].ActualLength
			t.packets[i].Status = statusFromIOReturn(packets[i].Status)
		} else {
			t.packets[i].Status = TransferCancelled
		}
	}
	t.status, t.err = t.h.ioResult(result)
	close(t.done)
	t.mu.Unlock()

	t.h.amu.Lock()
	delete(t.h.inflight, t)
	t.h.amu.Unlock()
}

// Done is closed when the transfer completes.
func (t *IsoTransfer) Done() <-chan struct{} { return t.done }

// Status returns the overall completion status, TransferPending until Done is
// closed.
func (t *IsoTransfer) Status() TransferStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status
}

// Packets returns a copy of the per-packet results. They are valid only after
// Done is closed.
func (t *IsoTransfer) Packets() []IsoPacket {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.packets)
}

// PacketBuffer returns the sub-slice of the transfer buffer for packet i, at its
// full requested length, or nil when i is out of range. For an IN packet,
// Packets()[i].ActualLength gives the valid extent.
func (t *IsoTransfer) PacketBuffer(i int) []byte {
	return isoPacketBuffer(t.dataBuf, t.packets, i)
}

// Cancel requests cancellation of an in-flight transfer. It returns once the
// request is issued; the transfer then completes and Done is closed. Cancelling a
// completed transfer does nothing.
func (t *IsoTransfer) Cancel() error {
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

// Wait blocks until the transfer completes, or cancels it if ctx is cancelled
// first. Per-packet results are then available from Packets.
func (t *IsoTransfer) Wait(ctx context.Context) error {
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
		if status == TransferCancelled {
			return ctx.Err()
		}
		return err
	}
}
