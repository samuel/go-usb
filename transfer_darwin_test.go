package usb

import (
	"context"
	"errors"
	"testing"

	"samuelks.com/usb/internal/iokit"
)

func TestStatusFromIOReturn(t *testing.T) {
	tests := []struct {
		name   string
		result uint32
		want   TransferStatus
	}{
		{"kIOReturnSuccess", iokit.ReturnSuccess, TransferCompleted},
		{"kIOReturnUnderrun", iokit.ReturnUnderrun, TransferCompleted},
		{"kIOReturnAborted", iokit.ReturnAborted, TransferCancelled},
		{"kIOUSBTransactionReturned", iokit.USBTransactionReturned, TransferCancelled},
		{"kIOUSBPipeStalled", iokit.USBPipeStalled, TransferStall},
		{"kUSBHostReturnPipeStalled", iokit.USBHostPipeStalled, TransferStall},
		{"kIOReturnTimeout", iokit.ReturnTimeout, TransferTimedOut},
		{"kIOUSBTransactionTimeout", iokit.USBTransactionTimeout, TransferTimedOut},
		{"kIOReturnNoDevice", iokit.ReturnNoDevice, TransferNoDevice},
		{"kIOReturnNotResponding", iokit.ReturnNotResponding, TransferNoDevice},
		{"kIOReturnOverrun", iokit.ReturnOverrun, TransferOverflow},
		{"kIOUSBUnknownPipeErr", 0xe0004061, TransferError},
		{"kIOUSBTooManyPipesErr", 0xe0004060, TransferError},
		{"kIOReturnExclusiveAccess", iokit.ReturnExclusiveAccess, TransferError},
	}
	for _, tt := range tests {
		if got := statusFromIOReturn(tt.result); got != tt.want {
			t.Errorf("statusFromIOReturn(%s %#x) = %v, want %v", tt.name, tt.result, got, tt.want)
		}
	}
}

// IOReturn codes match the public sentinels, so callers never need iokit.
func TestReturnErrorSentinels(t *testing.T) {
	cases := []struct {
		code uint32
		want error
	}{
		{iokit.ReturnNoDevice, ErrNoDevice},
		{iokit.ReturnNotResponding, ErrNoDevice},
		{iokit.ReturnExclusiveAccess, ErrAccess},
		{iokit.ReturnNotPrivileged, ErrAccess},
		{iokit.ReturnNotPermitted, ErrAccess},
		{iokit.ReturnBusy, ErrBusy},
		{iokit.ReturnTimeout, ErrTimeout},
		{iokit.USBTransactionTimeout, ErrTimeout},
		{iokit.USBPipeStalled, ErrTransferStall},
		{iokit.USBHostPipeStalled, ErrTransferStall},
	}
	for _, tc := range cases {
		if err := error(iokit.ReturnError(tc.code)); !errors.Is(err, tc.want) {
			t.Errorf("ReturnError(%#x) = %v, want %v", tc.code, err, tc.want)
		}
	}
	if errors.Unwrap(iokit.ReturnError(iokit.ReturnOverrun)) != nil {
		t.Error("an unmapped IOReturn unwrapped to a sentinel")
	}
}

// A transfer aborted by Close reports ErrHandleClosed; one the caller cancels
// reports context.Canceled.
func TestIOResultClosing(t *testing.T) {
	var h DeviceHandle
	if _, err := h.ioResult(iokit.ReturnAborted); !errors.Is(err, context.Canceled) {
		t.Errorf("aborted = %v, want context.Canceled", err)
	}
	if status, err := h.ioResult(iokit.USBPipeStalled); status != TransferStall || !errors.Is(err, ErrTransferStall) {
		t.Errorf("stall = (%v, %v), want ErrTransferStall", status, err)
	}
	h.closing.Store(true)
	if _, err := h.ioResult(iokit.ReturnAborted); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("aborted while closing = %v, want ErrHandleClosed", err)
	}
}

// WithShortNotOK is emulated on completion: an IN transfer that fills less
// than its buffer completes as TransferShort; a full one completes normally.
func TestShortNotOKEmulation(t *testing.T) {
	h := &DeviceHandle{inflight: map[asyncTransfer]struct{}{}}
	for _, tc := range []struct {
		n    int
		want TransferStatus
	}{{13, TransferShort}, {64, TransferCompleted}} {
		tr := &Transfer{h: h, buf: make([]byte, 64), shortNotOK: true, done: make(chan struct{})}
		tr.complete(iokit.ReturnUnderrun, tc.n)
		n, err := tr.Result()
		if tr.Status() != tc.want || n != tc.n {
			t.Errorf("n=%d: status %v, n %d, want %v", tc.n, tr.Status(), n, tc.want)
		}
		if (tc.want == TransferShort) != errors.Is(err, ErrShortTransfer) {
			t.Errorf("n=%d: err = %v", tc.n, err)
		}
	}
}
