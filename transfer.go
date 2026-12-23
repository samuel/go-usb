package usb

import (
	"context"
	"errors"
	"fmt"
	"math"

	"samuelks.com/usb/internal/usberr"
)

// TransferStatus is the completion status of an asynchronous transfer.
type TransferStatus int

const (
	// TransferPending means the transfer has not completed yet.
	TransferPending TransferStatus = iota
	// TransferCompleted means the transfer finished successfully.
	TransferCompleted
	// TransferError means the transfer failed for an unspecified reason.
	TransferError
	// TransferTimedOut means IOKit timed the transfer out; macOS control
	// transfers set that timeout from the ctx deadline. On FreeBSD the kernel
	// reports it for isochronous transfers ended by the cancellation of another.
	// Linux does not report it: a transfer ended by its ctx reports
	// TransferCancelled.
	TransferTimedOut
	// TransferCancelled means the transfer was cancelled.
	TransferCancelled
	// TransferStall means the endpoint stalled.
	TransferStall
	// TransferNoDevice means the device was disconnected.
	TransferNoDevice
	// TransferOverflow means the device sent more data than the buffer holds.
	TransferOverflow
	// TransferShort means an IN transfer submitted with WithShortNotOK received
	// fewer bytes than its buffer holds.
	TransferShort
)

// String returns a human-readable name for the status.
func (s TransferStatus) String() string {
	switch s {
	case TransferPending:
		return "pending"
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
	case TransferShort:
		return "short"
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

// Errors a transfer or device operation may report, on every platform. Each
// is matched with errors.Is; on Linux and FreeBSD the underlying errno of a
// failed system call matches too.
var (
	// ErrNoDevice means the device was disconnected.
	ErrNoDevice = usberr.ErrNoDevice
	// ErrTimeout means the operation timed out in the kernel or the device.
	ErrTimeout = usberr.ErrTimeout
	// ErrBusy means the resource is in use, such as an interface another
	// process or a kernel driver has claimed.
	ErrBusy = usberr.ErrBusy
	// ErrAccess means access was denied: a permission failure, or on macOS a
	// device or interface opened exclusively by other software.
	ErrAccess = usberr.ErrAccess
	// ErrTransferStall means the endpoint stalled.
	ErrTransferStall = usberr.ErrTransferStall
	// ErrTransferOverflow means the device sent more data than the buffer holds.
	ErrTransferOverflow = errors.New("usb: transfer overflow")
	// ErrShortTransfer means an IN transfer submitted with WithShortNotOK
	// received fewer bytes than its buffer holds.
	ErrShortTransfer = errors.New("usb: short transfer")
	// ErrTransferError means the transfer failed for another reason.
	ErrTransferError = errors.New("usb: transfer error")
)

// statusError maps a completed transfer's status to the error it reports. A
// transfer cancelled by Close reports ErrHandleClosed rather than
// context.Canceled. cause, the platform's own code for a failure, is wrapped
// alongside the sentinel.
func statusError(status TransferStatus, closing bool, cause error) error {
	var sentinel error
	switch status {
	case TransferCompleted:
		return nil
	case TransferCancelled:
		if closing {
			return ErrHandleClosed
		}
		return context.Canceled
	case TransferStall:
		sentinel = ErrTransferStall
	case TransferOverflow:
		sentinel = ErrTransferOverflow
	case TransferNoDevice:
		sentinel = ErrNoDevice
	case TransferTimedOut:
		sentinel = ErrTimeout
	case TransferShort:
		sentinel = ErrShortTransfer
	default:
		sentinel = ErrTransferError
	}
	if cause == nil {
		return sentinel
	}
	return fmt.Errorf("%w: %w", sentinel, cause)
}

// SubmitOption configures an asynchronous bulk or interrupt transfer.
type SubmitOption func(*submitConfig)

type submitConfig struct {
	shortNotOK bool
}

// WithShortNotOK makes an IN transfer that receives fewer bytes than its buffer
// holds complete with TransferShort and ErrShortTransfer instead of succeeding;
// Result still reports the bytes received. It has no effect on OUT transfers.
func WithShortNotOK() SubmitOption {
	return func(c *submitConfig) { c.shortNotOK = true }
}

func submitOptions(opts []SubmitOption) submitConfig {
	var c submitConfig
	for _, opt := range opts {
		opt(&c)
	}
	return c
}

// maxControlData is the largest data stage a control transfer can carry: its
// length travels in the 16-bit wLength field.
const maxControlData = 0xFFFF

// maxTransferLength is the largest buffer any transfer, sync or async, accepts.
// The kernel and IOKit carry transfer lengths as 32-bit integers.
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

// checkTransferLength rejects a buffer longer than maxTransferLength.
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
