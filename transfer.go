package usb

import (
	"context"
	"errors"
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
