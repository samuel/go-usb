package usb

import (
	"context"
	"errors"
	"fmt"
	"math"
)

// TransferStatus is the completion status of an asynchronous transfer.
type TransferStatus int

const (
	// TransferCompleted means the transfer finished successfully.
	TransferCompleted TransferStatus = iota
	// TransferError means the transfer failed for an unspecified reason.
	TransferError
	// TransferTimedOut means the transfer's context deadline expired.
	TransferTimedOut
	// TransferCancelled means the transfer was cancelled.
	TransferCancelled
	// TransferStall means the endpoint stalled.
	TransferStall
	// TransferNoDevice means the device was disconnected.
	TransferNoDevice
	// TransferOverflow means the device sent more data than the buffer holds.
	TransferOverflow
)

// String returns a human-readable name for the status.
func (s TransferStatus) String() string {
	switch s {
	case TransferCompleted:
		return "completed"
	case TransferError:
		return "error"
	case TransferTimedOut:
		return "timed out"
	case TransferCancelled:
		return "cancelled"
	case TransferStall:
		return "stall"
	case TransferNoDevice:
		return "no device"
	case TransferOverflow:
		return "overflow"
	default:
		return "unknown"
	}
}

// IsoPacket is one packet of an isochronous transfer.
type IsoPacket struct {
	// Length is the requested length, set before submitting.
	Length int
	// ActualLength and Status are filled in on completion.
	ActualLength int
	Status       TransferStatus
}

// Errors a transfer may complete with.
var (
	ErrTransferStall    = errors.New("usb: endpoint stalled")
	ErrTransferOverflow = errors.New("usb: transfer overflow")
	ErrTransferError    = errors.New("usb: transfer error")
)

// statusError maps a status to the error a completed transfer reports.
func statusError(status TransferStatus) error {
	switch status {
	case TransferCompleted:
		return nil
	case TransferStall:
		return ErrTransferStall
	case TransferOverflow:
		return ErrTransferOverflow
	case TransferCancelled:
		return context.Canceled
	case TransferNoDevice:
		return ErrDeviceNotFound
	default:
		return ErrTransferError
	}
}

// maxControlData is the largest data stage a control transfer can carry: its
// length travels in the 16-bit wLength field.
const maxControlData = 0xFFFF

// maxTransferLength is the largest buffer an asynchronous transfer accepts. The
// kernel and IOKit carry transfer lengths as 32-bit integers.
const maxTransferLength = math.MaxInt32

// endpointAddress combines an endpoint and a transfer direction into an
// endpoint address. endpoint may be the bare number (0-15) or a full address
// whose direction bit agrees with dir; a mismatch, such as 0x81 with
// DirectionOut, is rejected rather than silently using the endpoint's
// direction.
func endpointAddress(endpoint int, dir Direction) (uint8, error) {
	if dir != DirectionIn && dir != DirectionOut {
		return 0, fmt.Errorf("usb: invalid direction %#x", int(dir))
	}
	if endpoint < 0 || endpoint&^0x8f != 0 {
		return 0, fmt.Errorf("usb: invalid endpoint %#x", endpoint)
	}
	if endpoint&0x80 != 0 && dir != DirectionIn {
		return 0, fmt.Errorf("usb: endpoint %#x is IN but the direction is OUT", endpoint)
	}
	return uint8(endpoint) | uint8(dir), nil
}

// checkTransferLength rejects a buffer too long for an asynchronous transfer.
func checkTransferLength(n int) error {
	if n > maxTransferLength {
		return fmt.Errorf("usb: transfer length %d exceeds %d", n, maxTransferLength)
	}
	return nil
}

// isoTotal validates an isochronous transfer's packet lengths against buf and
// maxPacket, the largest length one packet may request, and returns their sum.
func isoTotal(buf []byte, packetLengths []int, maxPacket int) (int, error) {
	if len(packetLengths) == 0 {
		return 0, errors.New("usb: iso transfer needs at least one packet")
	}
	var total int
	for i, l := range packetLengths {
		if l < 0 || l > maxPacket {
			return 0, fmt.Errorf("usb: iso packet %d length %d is outside [0, %d]", i, l, maxPacket)
		}
		total += l
	}
	if total > len(buf) {
		return 0, fmt.Errorf("usb: iso packet lengths sum to %d, exceeds buffer length %d", total, len(buf))
	}
	if err := checkTransferLength(total); err != nil {
		return 0, err
	}
	return total, nil
}

// isoPacketBuffer returns the sub-slice of buf holding packet i, or nil when i
// is out of range.
func isoPacketBuffer(buf []byte, packets []IsoPacket, i int) []byte {
	if i < 0 || i >= len(packets) {
		return nil
	}
	off := 0
	for j := range i {
		off += packets[j].Length
	}
	return buf[off : off+packets[i].Length]
}
