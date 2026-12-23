package usb

import (
	"context"
	"fmt"
	"slices"

	"samuelks.com/usb/internal/ugen"
)

// Transfer types, the low two bits of an endpoint's bmAttributes.
const (
	endpointIsochronous = 0x01
	endpointBulk        = 0x02
	endpointInterrupt   = 0x03
)

// IsoTransfer is an in-flight or completed asynchronous isochronous transfer.
// Obtain one from DeviceHandle.SubmitIso, await it with Wait or Done, then read
// per-packet results with Packets and per-packet data with PacketBuffer.
type IsoTransfer struct {
	baseTransfer
	buf     []byte
	packets []IsoPacket
}

// SubmitIso submits an asynchronous isochronous transfer on the given endpoint
// of a claimed interface. All packets share buf, laid out back to back at the
// requested packetLengths, whose sum must not exceed len(buf). The transfer is
// scheduled as soon as possible.
//
// The kernel limits a transfer to 120 packets at low and full speed and 960
// above, and each packet to the endpoint's maximum. It reports no status for
// single packets, so every packet has the status of the whole transfer.
func (h *DeviceHandle) SubmitIso(endpoint int, dir Direction, buf []byte, packetLengths []int) (*IsoTransfer, error) {
	addr, err := endpointAddress(endpoint, dir)
	if err != nil {
		return nil, err
	}
	if _, err := isoTotal(buf, packetLengths, maxTransferLength); err != nil {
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
	if ep.Attributes&0x03 != endpointIsochronous {
		return nil, fmt.Errorf("usb: endpoint %#x is not isochronous", addr)
	}
	info, err := h.desc.Info()
	if err != nil {
		return nil, err
	}
	limit := ugen.MaxIsoFramesFS
	if info.Speed >= ugen.SpeedHigh {
		limit = ugen.MaxIsoFramesHS
	}
	if len(packetLengths) > limit {
		return nil, fmt.Errorf("usb: iso transfer has %d packets, more than the kernel's limit of %d", len(packetLengths), limit)
	}

	t := &IsoTransfer{buf: buf, packets: make([]IsoPacket, len(packetLengths))}
	t.req = ugen.Transfer{Endpoint: addr, Isochronous: true, Buffers: make([][]byte, len(packetLengths))}
	var off int
	for i, l := range packetLengths {
		t.packets[i].Length = l
		t.req.Buffers[i] = buf[off : off+l]
		off += l
	}
	if err := t.submit(h, t.complete); err != nil {
		return nil, err
	}
	return t, nil
}

func (t *IsoTransfer) complete(r ugen.Result) {
	t.mu.Lock()
	defer t.mu.Unlock()
	status, err := t.h.ugenResult(r)
	for i := range t.packets {
		t.packets[i].Status = status
		if i < len(r.Lengths) {
			t.packets[i].ActualLength = r.Lengths[i]
		}
	}
	t.finish(status, err)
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
	return isoPacketBuffer(t.buf, t.packets, i)
}

// Wait blocks until the transfer completes, or cancels it if ctx is cancelled
// first. Per-packet results are then available from Packets.
func (t *IsoTransfer) Wait(ctx context.Context) error {
	return t.waitDone(ctx)
}
