package usb

import (
	"context"
	"errors"
	"math"
	"testing"
)

func TestEndpointAddress(t *testing.T) {
	cases := []struct {
		endpoint int
		dir      Direction
		want     uint8
		wantErr  bool
	}{
		{0x01, DirectionIn, 0x81, false}, // bare number plus direction
		{0x81, DirectionIn, 0x81, false}, // full address agreeing with dir
		{0x02, DirectionOut, 0x02, false},
		{0x0f, DirectionOut, 0x0f, false},
		{0x81, DirectionOut, 0, true}, // IN address with an OUT direction
		{0x10, DirectionIn, 0, true},  // reserved bits set
		{0x100, DirectionOut, 0, true},
		{-1, DirectionOut, 0, true},
		{0x01, Direction(0x40), 0, true}, // not a direction
	}
	for _, tc := range cases {
		got, err := endpointAddress(tc.endpoint, tc.dir)
		if (err != nil) != tc.wantErr {
			t.Errorf("endpointAddress(%#x, %#x) err = %v, want error %v", tc.endpoint, int(tc.dir), err, tc.wantErr)
			continue
		}
		if !tc.wantErr && got != tc.want {
			t.Errorf("endpointAddress(%#x, %#x) = %#x, want %#x", tc.endpoint, int(tc.dir), got, tc.want)
		}
	}
}

func TestIsoTotal(t *testing.T) {
	buf := make([]byte, 100)
	cases := []struct {
		name      string
		lengths   []int
		maxPacket int
		want      int
		wantErr   bool
	}{
		{"ok", []int{10, 20, 30}, 1024, 60, false},
		{"no packets", nil, 1024, 0, true},
		{"negative length", []int{10, -5, 30}, 1024, 0, true},
		{"over max packet", []int{10, 70000}, math.MaxUint16, 0, true},
		{"exceeds buffer", []int{60, 60}, 1024, 0, true},
	}
	for _, tc := range cases {
		got, err := isoTotal(buf, tc.lengths, tc.maxPacket)
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: err = %v, want error %v", tc.name, err, tc.wantErr)
			continue
		}
		if !tc.wantErr && got != tc.want {
			t.Errorf("%s: total = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestIsoPacketBufferBounds(t *testing.T) {
	buf := []byte{0, 1, 2, 3, 4, 5}
	packets := []IsoPacket{{Length: 2}, {Length: 3}, {Length: 1}}
	if got := isoPacketBuffer(buf, packets, 1); string(got) != string([]byte{2, 3, 4}) {
		t.Errorf("packet 1 = %v, want [2 3 4]", got)
	}
	for _, i := range []int{-1, 3, 100} {
		if got := isoPacketBuffer(buf, packets, i); got != nil {
			t.Errorf("packet %d = %v, want nil for an out-of-range index", i, got)
		}
	}
}

func TestCheckTransferLength(t *testing.T) {
	if err := checkTransferLength(maxTransferLength); err != nil {
		t.Errorf("max length rejected: %v", err)
	}
	// On a 32-bit platform no int exceeds the limit. The value is computed at
	// run time so the test still compiles there.
	if over := int64(maxTransferLength) + 1; over <= math.MaxInt {
		if err := checkTransferLength(int(over)); err == nil {
			t.Error("length over MaxInt32 accepted")
		}
	}
}

func TestStatusError(t *testing.T) {
	cause := errors.New("cause")
	cases := []struct {
		status  TransferStatus
		closing bool
		want    error
	}{
		{TransferCancelled, false, context.Canceled},
		{TransferCancelled, true, ErrHandleClosed},
		{TransferStall, false, ErrTransferStall},
		{TransferOverflow, false, ErrTransferOverflow},
		{TransferNoDevice, false, ErrNoDevice},
		{TransferTimedOut, false, ErrTimeout},
		{TransferShort, false, ErrShortTransfer},
		{TransferError, false, ErrTransferError},
	}
	for _, tc := range cases {
		err := statusError(tc.status, tc.closing, cause)
		if !errors.Is(err, tc.want) {
			t.Errorf("statusError(%v, %v) = %v, want %v", tc.status, tc.closing, err, tc.want)
		}
		if tc.status != TransferCancelled && !errors.Is(err, cause) {
			t.Errorf("statusError(%v) = %v, does not wrap its cause", tc.status, err)
		}
	}
	if err := statusError(TransferCompleted, true, nil); err != nil {
		t.Errorf("statusError(completed) = %v, want nil", err)
	}
	var zero TransferStatus
	if zero != TransferPending || zero.String() != "pending" {
		t.Errorf("zero TransferStatus = %v, want pending", zero)
	}
}
