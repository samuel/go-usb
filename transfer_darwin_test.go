package usb

import (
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
