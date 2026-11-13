package usb

import (
	"context"
	"errors"
	"fmt"
	"unsafe"

	"samuelks.com/usb/internal/usbfs"
)

// IsoTransfer is an in-flight or completed asynchronous isochronous transfer.
// Obtain one from DeviceHandle.SubmitIso, await it with Wait or Done, then read
// per-packet results with Packets and per-packet data with PacketBuffer.
type IsoTransfer struct {
	baseTransfer
	backing []uint64              // URB and packet descriptors; alive while in flight
	dataBuf []byte                // payload buffer; alive while in flight
	descs   []usbfs.ISOPacketDesc // overlays backing; read on completion
	packets []IsoPacket
}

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

	urb, descs, backing := usbfs.NewISOURB(len(packetLengths))
	var bufPtr uintptr
	if len(buf) != 0 {
		bufPtr = uintptr(unsafe.Pointer(&buf[0]))
	}
	urb.Type = usbfs.URBTypeISO
	urb.Endpoint = byte(endpoint) | byte(dir)
	urb.Buffer = bufPtr
	urb.BufferLength = int32(total)
	urb.NumberOfPackets = int32(len(packetLengths))

	packets := make([]IsoPacket, len(packetLengths))
	for i, l := range packetLengths {
		descs[i].Length = uint32(l)
		packets[i].Length = l
	}

	t := &IsoTransfer{
		baseTransfer: baseTransfer{handle: h, urb: urb, done: make(chan struct{})},
		backing:      backing,
		dataBuf:      buf,
		descs:        descs,
		packets:      packets,
	}
	if err := h.register(t, urb); err != nil {
		return nil, err
	}
	return t, nil
}

// complete reads the per-packet results from the kernel-filled descriptors.
func (t *IsoTransfer) complete(u *usbfs.URB) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.completed {
		return
	}
	t.completed = true
	for i := range t.packets {
		t.packets[i].ActualLength = int(t.descs[i].ActualLength)
		t.packets[i].Status = statusFromURB(int32(t.descs[i].Status))
	}
	t.status = statusFromURB(u.Status)
	t.err = statusError(t.status)
	close(t.done)
}

// Packets returns the per-packet descriptors. Only valid after Done is closed.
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

// Wait blocks until the transfer completes, or cancels it if ctx is cancelled
// first. Per-packet results are then available from Packets.
func (t *IsoTransfer) Wait(ctx context.Context) error {
	return t.waitDone(ctx)
}
