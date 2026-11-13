package usb

import (
	"context"
	"encoding/binary"
	"errors"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"samuelks.com/usb/internal/usbfs"
)

// waitSubmitted waits until the fake has seen n submitted URBs.
func waitSubmitted(t *testing.T, f *fakeDevice, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		f.h.amu.Lock()
		got := len(f.submitted)
		f.h.amu.Unlock()
		if got >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d of %d URBs submitted", got, n)
		}
		time.Sleep(time.Millisecond)
	}
}

// A sync read on an idle endpoint ends at the ctx deadline, after the URB is
// discarded, instead of blocking forever.
func TestSyncBulkDeadline(t *testing.T) {
	fake := &fakeDevice{discardCompletes: true}
	h := newTestHandle(fake, false)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	n, err := h.BulkTransfer(ctx, 1, DirectionIn, make([]byte, 64))
	if !errors.Is(err, context.DeadlineExceeded) || n != 0 {
		t.Errorf("BulkTransfer = (%d, %v), want (0, DeadlineExceeded)", n, err)
	}
	if !containsOp(fake.ops, "discard") {
		t.Errorf("the timed-out URB was not discarded: ops=%v", fake.ops)
	}
}

// Plain cancellation, with no deadline, ends a blocked sync transfer.
func TestSyncTransferCancel(t *testing.T) {
	fake := &fakeDevice{discardCompletes: true}
	h := newTestHandle(fake, false)
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		_, err := h.InterruptTransfer(ctx, 1, DirectionIn, make([]byte, 8))
		errc <- err
	}()
	waitSubmitted(t, fake, 1)
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("InterruptTransfer = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not end the sync transfer")
	}
}

// Close ends a sync transfer blocked with no deadline with ErrHandleClosed,
// even when releasing the interface kills the URB with -ESHUTDOWN, and a
// Cancel racing the Close never reaches the closed fd.
func TestCloseEndsBlockedSyncTransfer(t *testing.T) {
	fake := &fakeDevice{releaseKills: true}
	h := newTestHandle(fake, false)
	if err := h.ClaimInterface(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	errc := make(chan error, 1)
	go func() {
		_, err := h.BulkTransfer(context.Background(), 1, DirectionIn, make([]byte, 64))
		errc <- err
	}()
	waitSubmitted(t, fake, 1)
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errc:
		if !errors.Is(err, ErrHandleClosed) {
			t.Errorf("BulkTransfer ended by Close = %v, want ErrHandleClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not end the blocked sync transfer")
	}
	if err := h.useFD(func() error { t.Error("useFD ran after Close"); return nil }); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("useFD after Close = %v, want ErrHandleClosed", err)
	}
	if _, err := h.AllocDMABuffer(64); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("AllocDMABuffer after Close = %v, want ErrHandleClosed", err)
	}
	if _, err := h.AllocStreams(4, []int{0x81}); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("AllocStreams after Close = %v, want ErrHandleClosed", err)
	}
}

// Sync IN and OUT transfers run concurrently: a blocked IN does not hold up an
// OUT on another endpoint.
func TestSyncTransfersConcurrent(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	ctx := context.Background()

	var wg sync.WaitGroup
	results := make([]int, 2)
	errs := make([]error, 2)
	wg.Go(func() { results[0], errs[0] = h.BulkTransfer(ctx, 1, DirectionIn, make([]byte, 64)) })
	wg.Go(func() { results[1], errs[1] = h.BulkTransfer(ctx, 2, DirectionOut, make([]byte, 32)) })
	waitSubmitted(t, fake, 2)

	// Complete the OUT first, then the IN.
	h.amu.Lock()
	in, out := fake.submitted[0], fake.submitted[1]
	h.amu.Unlock()
	if in.Endpoint != 0x81 {
		in, out = out, in
	}
	fake.complete(out, 0, 32)
	fake.complete(in, 0, 10)
	wg.Wait()
	for i, want := range []int{10, 32} {
		if errs[i] != nil || results[i] != want {
			t.Errorf("transfer %d = (%d, %v), want (%d, nil)", i, results[i], errs[i], want)
		}
	}
}

// A stalled sync control transfer reports ErrTransferStall, still matching
// the kernel's EPIPE.
func TestSyncStallSentinel(t *testing.T) {
	fake := &fakeDevice{controlFn: func(byte, byte, uint16, uint16, []byte) (int, error) {
		return 0, errors.New("stall")
	}}
	h := newTestHandle(fake, false)
	_, err := h.ControlTransfer(context.Background(), 0x80, 0x06, 0x0100, 0, make([]byte, 18))
	if !errors.Is(err, ErrTransferStall) || !errors.Is(err, unix.EPIPE) {
		t.Errorf("stalled ControlTransfer = %v, want ErrTransferStall wrapping EPIPE", err)
	}
}

// A sync control transfer sends the setup packet ahead of the data stage,
// copies OUT data in, and copies only the returned IN bytes back out.
func TestSyncControlTransferBuffers(t *testing.T) {
	var gotSetup [controlSetupSize]byte
	var gotOut []byte
	fake := &fakeDevice{controlFn: func(rt, req byte, value, index uint16, data []byte) (int, error) {
		gotSetup[0], gotSetup[1] = rt, req
		binary.LittleEndian.PutUint16(gotSetup[2:], value)
		binary.LittleEndian.PutUint16(gotSetup[4:], index)
		binary.LittleEndian.PutUint16(gotSetup[6:], uint16(len(data)))
		if rt&reqDirIn != 0 {
			return copy(data, []byte{0xaa, 0xbb}), nil
		}
		gotOut = append([]byte(nil), data...)
		return len(data), nil
	}}
	h := newTestHandle(fake, false)
	ctx := context.Background()

	in := []byte{1, 1, 1, 1}
	n, err := h.ControlTransfer(ctx, 0x80, 0x06, 0x0100, 0x0409, in)
	if err != nil || n != 2 {
		t.Fatalf("IN ControlTransfer = (%d, %v), want (2, nil)", n, err)
	}
	if want := []byte{0xaa, 0xbb, 1, 1}; string(in) != string(want) {
		t.Errorf("IN data = % x, want % x", in, want)
	}
	if want := [controlSetupSize]byte{0x80, 0x06, 0x00, 0x01, 0x09, 0x04, 4, 0}; gotSetup != want {
		t.Errorf("setup = % x, want % x", gotSetup, want)
	}
	if fake.submitted[0].Type != usbfs.URBTypeControl || fake.submitted[0].Endpoint != 0 {
		t.Errorf("control URB type %d endpoint %#x, want control on endpoint 0", fake.submitted[0].Type, fake.submitted[0].Endpoint)
	}

	if _, err := h.ControlTransfer(ctx, 0x40, 0x01, 0, 0, []byte{7, 8, 9}); err != nil {
		t.Fatal(err)
	}
	if string(gotOut) != string([]byte{7, 8, 9}) {
		t.Errorf("OUT data = % x, want 07 08 09", gotOut)
	}

	if _, err := h.ControlTransfer(ctx, 0x80, 0x06, 0, 0, make([]byte, maxControlData+1)); err == nil {
		t.Error("a control data stage over wLength max was accepted")
	}
}

// ActiveConfiguration reads GET_CONFIGURATION over a control transfer.
func TestActiveConfigurationViaControl(t *testing.T) {
	fake := &fakeDevice{controlFn: func(rt, req byte, _, _ uint16, data []byte) (int, error) {
		if rt != reqDirIn || req != reqGetConfiguration || len(data) != 1 {
			t.Errorf("request = %#x/%#x len %d, want GET_CONFIGURATION", rt, req, len(data))
		}
		data[0] = 2
		return 1, nil
	}}
	h := newTestHandle(fake, false)
	cfg, err := h.ActiveConfiguration(context.Background())
	if err != nil || cfg != 2 {
		t.Errorf("ActiveConfiguration = (%d, %v), want (2, nil)", cfg, err)
	}
}
