package usb

import (
	"context"
	"errors"
	"fmt"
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
	iface    *iokit.Interface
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

// failOnClose force-completes the transfer as cancelled when the handle is
// closed and no real completion can arrive.
func (t *IsoTransfer) failOnClose() {
	t.cid.Forget()
	t.complete(iokit.ReturnAborted, nil)
}

func (t *IsoTransfer) owner() *iokit.Interface { return t.iface }

func (t *IsoTransfer) abort() error { return t.iface.AbortPipe(t.endpoint) }

// SubmitIso submits an asynchronous isochronous transfer on the given endpoint.
// All packets share buf, laid out back to back at the requested packetLengths,
// whose sum must not exceed len(buf).
func (h *DeviceHandle) SubmitIso(endpoint int, dir Direction, buf []byte, packetLengths []int) (*IsoTransfer, error) {
	if len(packetLengths) == 0 {
		return nil, errors.New("usb: iso transfer needs at least one packet")
	}
	var total int
	for _, l := range packetLengths {
		total += l
	}
	if total > len(buf) {
		return nil, fmt.Errorf("usb: iso packet lengths sum to %d, exceeds buffer length %d", total, len(buf))
	}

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
	t.status = statusFromIOReturn(result)
	t.err = statusError(t.status)
	close(t.done)
	t.mu.Unlock()

	t.h.amu.Lock()
	delete(t.h.inflight, t)
	t.h.amu.Unlock()
}

// Done is closed when the transfer completes.
func (t *IsoTransfer) Done() <-chan struct{} { return t.done }

// Status returns the overall completion status. It is valid only after Done is
// closed.
func (t *IsoTransfer) Status() TransferStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status
}

// Packets returns the per-packet results. They are valid only after Done is
// closed.
func (t *IsoTransfer) Packets() []IsoPacket {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.packets
}

// PacketBuffer returns the sub-slice of the transfer buffer for packet i, at its
// full requested length. For an IN packet, Packets()[i].ActualLength gives the
// valid extent.
func (t *IsoTransfer) PacketBuffer(i int) []byte {
	off := 0
	for j := range i {
		off += t.packets[j].Length
	}
	return t.dataBuf[off : off+t.packets[i].Length]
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
