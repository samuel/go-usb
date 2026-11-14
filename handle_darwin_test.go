package usb

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"samuelks.com/usb/internal/iokit"
)

func TestDeviceOpenSeam(t *testing.T) {
	orig := openDevice
	t.Cleanup(func() { openDevice = orig })

	var gotLoc uint32
	f := newFakeDevice()
	openDevice = func(loc uint32) (ioDevice, error) {
		gotLoc = loc
		return f, nil
	}
	d := &Device{DevPath: "iokit://538181632"}
	h, err := d.Open()
	if err != nil {
		t.Fatal(err)
	}
	if gotLoc != 538181632 || h.Device() != d {
		t.Errorf("opened locationID %d, device %p", gotLoc, h.Device())
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}

	openDevice = func(uint32) (ioDevice, error) { return nil, iokit.ReturnError(iokit.ReturnNoDevice) }
	if _, err := d.Open(); !errors.Is(err, ErrNoDevice) {
		t.Errorf("open error = %v, want ErrNoDevice", err)
	}
	if _, err := (&Device{}).Open(); err == nil {
		t.Error("opening a device without an IOKit path succeeded")
	}
}

func TestClaimReleaseClose(t *testing.T) {
	f := newFakeDevice()
	h := openFake(t, f)
	ctx := context.Background()

	if err := h.ClaimInterface(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if err := h.ClaimInterface(ctx, 0); err != nil { // already claimed: no reopen
		t.Fatal(err)
	}
	if err := h.ClaimInterface(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := h.ClaimInterface(ctx, 9); !errors.Is(err, ErrNoDevice) {
		t.Errorf("claim of a missing interface = %v", err)
	}
	if err := h.ReleaseInterface(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := h.ReleaseInterface(ctx, 1); err != nil { // not claimed: nothing to do
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil { // idempotent
		t.Fatal(err)
	}
	want := []string{"open iface 0", "open iface 1", "close iface 1", "close iface 0", "close"}
	if got := f.callLog(); !slices.Equal(got, want) {
		t.Errorf("calls = %q, want %q", got, want)
	}
}

func TestUseAfterClose(t *testing.T) {
	f := newFakeDevice()
	h := openFake(t, f)
	ctx := context.Background()
	if err := h.ClaimInterface(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	ops := map[string]func() error{
		"ClaimInterface":         func() error { return h.ClaimInterface(ctx, 0) },
		"ReleaseInterface":       func() error { return h.ReleaseInterface(ctx, 0) },
		"SetInterfaceAltSetting": func() error { return h.SetInterfaceAltSetting(ctx, 0, 1) },
		"SetConfiguration":       func() error { return h.SetConfiguration(ctx, 1) },
		"Reset":                  func() error { return h.Reset(ctx) },
		"ClearHalt":              func() error { return h.ClearHalt(ctx, 0x81) },
		"ResetEndpoint":          func() error { return h.ResetEndpoint(ctx, 0x81) },
		"ActiveConfiguration":    func() error { _, err := h.ActiveConfiguration(ctx); return err },
		"ControlTransfer":        func() error { _, err := h.ControlTransfer(ctx, 0x80, 6, 0x100, 0, make([]byte, 18)); return err },
		"BulkTransfer":           func() error { _, err := h.BulkTransfer(ctx, 0x81, DirectionIn, make([]byte, 8)); return err },
		"SubmitBulk":             func() error { _, err := h.SubmitBulk(0x81, DirectionIn, make([]byte, 8)); return err },
		"SubmitIso":              func() error { _, err := h.SubmitIso(0x81, DirectionIn, make([]byte, 8), []int{8}); return err },
		"SubmitBulkStream":       func() error { _, err := h.SubmitBulkStream(0x81, DirectionIn, 1, make([]byte, 8)); return err },
		"AllocStreams":           func() error { _, err := h.AllocStreams(4, []int{0x81}); return err },
		"FreeStreams":            func() error { return h.FreeStreams([]int{0x81}) },
		"Speed":                  func() error { _, err := h.Speed(ctx); return err },
		"ConnectInfo":            func() error { _, err := h.ConnectInfo(ctx); return err },
		"KernelDriver":           func() error { _, err := h.KernelDriver(ctx, 0); return err },
		"Capabilities":           func() error { _, err := h.Capabilities(ctx); return err },
	}
	for name, op := range ops {
		if err := op(); !errors.Is(err, ErrHandleClosed) {
			t.Errorf("%s after Close = %v, want ErrHandleClosed", name, err)
		}
	}
	if got := f.callLog(); !slices.Equal(got, []string{"open iface 0", "close iface 0", "close"}) {
		t.Errorf("calls after Close reached the device: %q", got)
	}
}

// Transfers and endpoint operations go to the claimed interface that owns the
// endpoint, and fail for an endpoint no claimed interface has.
func TestEndpointRouting(t *testing.T) {
	f := newFakeDevice()
	h := openFake(t, f)
	ctx := context.Background()
	for _, n := range []int{0, 1} {
		if err := h.ClaimInterface(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	tr, err := h.SubmitInterrupt(0x83, DirectionIn, make([]byte, 4))
	if err != nil {
		t.Fatal(err)
	}
	if f.iface(1).numPending() != 1 || f.iface(0).numPending() != 0 {
		t.Fatal("interrupt IN on 0x83 was not submitted to interface 1")
	}
	if !f.ensured[f.iface(1)] {
		t.Error("interface 1's event source was not added to the run loop")
	}
	f.iface(1).complete(0x83, []byte{1, 2, 3})
	if n, err := tr.Wait(ctx); n != 3 || err != nil {
		t.Errorf("Wait = %d, %v", n, err)
	}

	if err := h.ClearHalt(ctx, 0x02); err != nil {
		t.Fatal(err)
	}
	if err := h.ResetEndpoint(ctx, 0x83); err != nil {
		t.Fatal(err)
	}
	if err := h.SetInterfaceAltSetting(ctx, 1, 2); err != nil {
		t.Fatal(err)
	}
	if got := f.callLog()[2:]; !slices.Equal(got, []string{"clear halt 0 0x2", "reset endpoint 1 0x83", "set alt 1 2"}) {
		t.Errorf("calls = %q", got)
	}

	if _, err := h.SubmitBulk(0x84, DirectionIn, make([]byte, 4)); err == nil {
		t.Error("submit on an endpoint no claimed interface has succeeded")
	}
	if err := h.ClearHalt(ctx, 0x84); err == nil {
		t.Error("ClearHalt on an unknown endpoint succeeded")
	}
	if _, err := h.SubmitBulk(0x81, DirectionOut, make([]byte, 4)); err == nil {
		t.Error("an IN endpoint address with DirectionOut was accepted")
	}
	if err := h.SetInterfaceAltSetting(ctx, 5, 0); err == nil {
		t.Error("SetInterfaceAltSetting on an unclaimed interface succeeded")
	}
}

// Close aborts in-flight transfers and waits for their completions before it
// closes the interfaces, whose event sources deliver them. The transfers
// complete with ErrHandleClosed.
func TestCloseCompletesInflightFake(t *testing.T) {
	f := newFakeDevice()
	h := openFake(t, f)
	if err := h.ClaimInterface(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	var trs []*Transfer
	for range 3 {
		tr, err := h.SubmitBulk(0x81, DirectionIn, make([]byte, 64))
		if err != nil {
			t.Fatal(err)
		}
		trs = append(trs, tr)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tr := range trs {
		requireDone(t, tr, TransferCancelled)
		if _, err := tr.Result(); !errors.Is(err, ErrHandleClosed) {
			t.Errorf("err = %v, want ErrHandleClosed", err)
		}
	}
	calls := f.callLog()
	if i, j := slices.Index(calls, "abort 0 0x81"), slices.Index(calls, "close iface 0"); i < 0 || j < i {
		t.Errorf("calls = %q: the abort must precede the interface close", calls)
	}
	if len(h.inflight) != 0 {
		t.Errorf("%d transfers still tracked", len(h.inflight))
	}
}

// When aborted completions never arrive, Close still returns with every
// transfer completed, force-completing the stragglers after drainTimeout.
func TestCloseForceCompletesStragglers(t *testing.T) {
	shortDrain(t)
	f := newFakeDevice()
	f.dropAborts = true
	h := openFake(t, f)
	if err := h.ClaimInterface(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	tr, err := h.SubmitBulk(0x81, DirectionIn, make([]byte, 64))
	if err != nil {
		t.Fatal(err)
	}
	ctl := make(chan error, 1)
	go func() {
		_, err := h.ControlTransfer(context.Background(), 0x80, 6, 0x100, 0, make([]byte, 18))
		ctl <- err
	}()
	waitFor(t, func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.pendingCtl) == 1 })

	start := time.Now()
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > time.Second {
		t.Errorf("Close took %v", time.Since(start))
	}
	requireDone(t, tr, TransferCancelled)
	if err := <-ctl; !errors.Is(err, ErrHandleClosed) {
		t.Errorf("control transfer = %v, want ErrHandleClosed", err)
	}
}

// ReleaseInterface completes only that interface's transfers.
func TestReleaseInterfaceCompletesItsTransfers(t *testing.T) {
	f := newFakeDevice()
	h := openFake(t, f)
	ctx := context.Background()
	for _, n := range []int{0, 1} {
		if err := h.ClaimInterface(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	tr0, err := h.SubmitBulk(0x81, DirectionIn, make([]byte, 64))
	if err != nil {
		t.Fatal(err)
	}
	tr1, err := h.SubmitInterrupt(0x83, DirectionIn, make([]byte, 4))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.ReleaseInterface(ctx, 0); err != nil {
		t.Fatal(err)
	}
	requireDone(t, tr0, TransferCancelled)
	if _, err := tr0.Result(); !errors.Is(err, context.Canceled) {
		t.Errorf("released transfer err = %v, want context.Canceled", err)
	}
	if tr1.Status() != TransferPending {
		t.Errorf("interface 1's transfer status = %v, want pending", tr1.Status())
	}
	// A transfer on the released interface is no longer routable.
	if _, err := h.SubmitBulk(0x81, DirectionIn, make([]byte, 4)); err == nil {
		t.Error("submit to a released interface succeeded")
	}
}

// Cancelling a transfer whose interface is released while Cancel waits for
// the handle lock must not call into the closed interface.
func TestCancelRacingRelease(t *testing.T) {
	shortDrain(t)
	f := newFakeDevice()
	f.dropAborts = true // leave the transfer to be force-completed
	h := openFake(t, f)
	ctx := context.Background()
	if err := h.ClaimInterface(ctx, 0); err != nil {
		t.Fatal(err)
	}
	tr, err := h.SubmitBulk(0x81, DirectionIn, make([]byte, 64))
	if err != nil {
		t.Fatal(err)
	}
	// Hold the handle lock so Cancel, having seen the transfer incomplete,
	// blocks on it while the interface is released underneath.
	h.mu.Lock()
	cancelled := make(chan error, 1)
	go func() { cancelled <- tr.Cancel() }()
	time.Sleep(10 * time.Millisecond) // let Cancel reach the lock
	errs := h.releaseInterfaces([]int{0})
	h.mu.Unlock()
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	if err := <-cancelled; err != nil {
		t.Errorf("Cancel = %v", err)
	}
	calls := f.callLog()
	if i := slices.Index(calls, "close iface 0"); i < 0 || slices.Contains(calls[i+1:], "abort 0 0x81") {
		t.Errorf("calls = %q: Cancel aborted the closed interface", calls)
	}
	requireDone(t, tr, TransferCancelled)
}

// A sync transfer's ctx deadline aborts the pipe and reports
// context.DeadlineExceeded; plain cancellation reports context.Canceled.
func TestSyncBulkContext(t *testing.T) {
	f := newFakeDevice()
	h := openFake(t, f)
	if err := h.ClaimInterface(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := h.BulkTransfer(ctx, 0x81, DirectionIn, make([]byte, 64)); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("deadline: err = %v", err)
	}
	if !slices.Contains(f.callLog(), "abort 0 0x81") {
		t.Error("the deadline did not abort the pipe")
	}

	ctx, cancel = context.WithCancel(context.Background())
	go func() {
		waitPending(t, f.iface(0), 1)
		cancel()
	}()
	if _, err := h.BulkTransfer(ctx, 0x81, DirectionIn, make([]byte, 64)); !errors.Is(err, context.Canceled) {
		t.Errorf("cancel: err = %v", err)
	}
}

// A blocked sync read holds no handle lock: an OUT transfer and a control
// transfer complete meanwhile, and Close ends the read with ErrHandleClosed.
func TestSyncReadDoesNotBlockHandleFake(t *testing.T) {
	f := newFakeDevice()
	f.controlFn = func(_, _ byte, _, _ uint16, data []byte) (uint32, int) {
		return iokit.ReturnSuccess, copy(data, []byte{18, 1})
	}
	h := openFake(t, f)
	ctx := context.Background()
	if err := h.ClaimInterface(ctx, 0); err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() {
		_, err := h.BulkTransfer(ctx, 0x81, DirectionIn, make([]byte, 64))
		read <- err
	}()
	in := f.iface(0)
	waitPending(t, in, 1)

	out := make(chan error, 1)
	go func() {
		n, err := h.BulkTransfer(ctx, 0x02, DirectionOut, make([]byte, 16))
		if err == nil && n != 16 {
			err = errors.New("short write")
		}
		out <- err
	}()
	waitPending(t, in, 2)
	in.complete(0x02, nil)
	if err := <-out; err != nil {
		t.Errorf("OUT during a blocked read: %v", err)
	}
	buf := make([]byte, 18)
	if n, err := h.ControlTransfer(ctx, 0x80, 6, 0x100, 0, buf); err != nil || n != 2 || buf[1] != 1 {
		t.Errorf("control during a blocked read = %d, %v", n, err)
	}

	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-read; !errors.Is(err, ErrHandleClosed) {
		t.Errorf("blocked read after Close = %v, want ErrHandleClosed", err)
	}
}

// A control transfer's ctx cancellation aborts pipe zero.
func TestControlTransferCancel(t *testing.T) {
	f := newFakeDevice()
	h := openFake(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		waitFor(t, func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.pendingCtl) == 1 })
		cancel()
	}()
	if _, err := h.ControlTransfer(ctx, 0x80, 6, 0x100, 0, make([]byte, 18)); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if !slices.Contains(f.callLog(), "abort control") {
		t.Error("cancellation did not abort pipe zero")
	}
}

func TestConfigurationAndReset(t *testing.T) {
	f := newFakeDevice()
	h := openFake(t, f)
	ctx := context.Background()
	if err := h.SetConfiguration(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if cfg, err := h.ActiveConfiguration(ctx); err != nil || cfg != 2 {
		t.Errorf("ActiveConfiguration = %d, %v", cfg, err)
	}
	if err := h.ClaimInterface(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if err := h.SetConfiguration(ctx, 1); err == nil {
		t.Error("SetConfiguration while an interface is claimed succeeded")
	}
	tr, err := h.SubmitBulk(0x81, DirectionIn, make([]byte, 64))
	if err != nil {
		t.Fatal(err)
	}
	// Reset releases the claimed interfaces, completing their transfers.
	if err := h.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	requireDone(t, tr, TransferCancelled)
	calls := f.callLog()
	if i, j := slices.Index(calls, "close iface 0"), slices.Index(calls, "reset"); i < 0 || j < i {
		t.Errorf("calls = %q: Reset must release the interface first", calls)
	}
}

// A shared handle, on a device another client holds open, refuses the
// operations that need the device opened.
func TestSharedHandle(t *testing.T) {
	f := newFakeDevice()
	f.shared = true
	h := openFake(t, f)
	ctx := context.Background()
	if err := h.SetConfiguration(ctx, 1); !errors.Is(err, ErrAccess) {
		t.Errorf("SetConfiguration = %v, want ErrAccess", err)
	}
	if err := h.Reset(ctx); !errors.Is(err, ErrAccess) {
		t.Errorf("Reset = %v, want ErrAccess", err)
	}
	if slices.Contains(f.callLog(), "reset") {
		t.Error("Reset reached the device")
	}
}

func TestDeviceQueries(t *testing.T) {
	f := newFakeDevice()
	f.speed = 0 // low speed
	f.address = 9
	f.owners[1] = "AppleUserUSBHostHIDDevice"
	h := openFake(t, f)
	ctx := context.Background()
	if s, err := h.Speed(ctx); s != SpeedLow || err != nil {
		t.Errorf("Speed = %v, %v", s, err)
	}
	if ci, err := h.ConnectInfo(ctx); ci != (ConnectInfo{DevNum: 9, LowSpeed: true}) || err != nil {
		t.Errorf("ConnectInfo = %+v, %v", ci, err)
	}
	if d, err := h.KernelDriver(ctx, 1); d != "AppleUserUSBHostHIDDevice" || err != nil {
		t.Errorf("KernelDriver(1) = %q, %v", d, err)
	}
	if d, err := h.KernelDriver(ctx, 0); d != "" || err != nil {
		t.Errorf("KernelDriver(0) = %q, %v", d, err)
	}
	if _, err := h.KernelDriver(ctx, 5); err == nil {
		t.Error("KernelDriver of a missing interface succeeded")
	}
}

func TestHubPortInfoFake(t *testing.T) {
	f := newFakeDevice()
	h := openFake(t, f)
	ctx := context.Background()
	if _, err := h.HubPortInfo(ctx); err == nil {
		t.Error("HubPortInfo on a non-hub succeeded")
	}
	f.hubPorts = []uint8{0, 5, 0, 9}
	info, err := h.HubPortInfo(ctx)
	if err != nil || info.NumPorts != 4 || !slices.Equal(info.Ports, []byte{0, 5, 0, 9}) {
		t.Errorf("HubPortInfo = %+v, %v", info, err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := h.HubPortInfo(ctx); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("HubPortInfo after Close = %v", err)
	}
}

func TestSpeedFromIOKit(t *testing.T) {
	for in, want := range map[uint8]Speed{0: SpeedLow, 1: SpeedFull, 2: SpeedHigh, 3: SpeedSuper, 4: SpeedSuperPlus, 5: SpeedSuperPlus, 9: SpeedUnknown} {
		if got := speedFromIOKit(in); got != want {
			t.Errorf("speedFromIOKit(%d) = %v, want %v", in, got, want)
		}
	}
}

func TestUnsupportedOps(t *testing.T) {
	h := openFake(t, newFakeDevice())
	ctx := context.Background()
	ops := map[string]func() error{
		"ClaimPort":      func() error { return h.ClaimPort(ctx, 1) },
		"ReleasePort":    func() error { return h.ReleasePort(ctx, 1) },
		"DropPrivileges": func() error { return h.DropPrivileges(ctx, 1) },
		"AllocDMABuffer": func() error { _, err := h.AllocDMABuffer(64); return err },
		"FreeDMABuffer":  func() error { return h.FreeDMABuffer(nil) },
	}
	for name, op := range ops {
		if err := op(); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s = %v, want ErrUnsupported", name, err)
		}
	}
}

// An isochronous transfer is scheduled isoFrameLatency frames ahead and
// reports per-packet results.
func TestSubmitIsoFake(t *testing.T) {
	f := newFakeDevice()
	h := openFake(t, f)
	if err := h.ClaimInterface(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	tr, err := h.SubmitIso(0x81, DirectionIn, make([]byte, 30), []int{10, 10, 10})
	if err != nil {
		t.Fatal(err)
	}
	in := f.iface(0)
	if p := in.pending[0]; p.frame != 1000+isoFrameLatency {
		t.Errorf("scheduled at frame %d", p.frame)
	}
	in.complete(0x81, make([]byte, 30))
	if err := tr.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i, p := range tr.Packets() {
		if p.ActualLength != 10 || p.Status != TransferCompleted {
			t.Errorf("packet %d = %+v", i, p)
		}
	}

	// Close completes an in-flight iso transfer.
	tr, err = h.SubmitIso(0x81, DirectionIn, make([]byte, 20), []int{10, 10})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	requireDone(t, tr, TransferCancelled)
}

// Cancelling a stream transfer aborts only its stream.
func TestStreamCancel(t *testing.T) {
	f := newFakeDevice()
	h := openFake(t, f)
	if err := h.ClaimInterface(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	f.iface(0).streamsMax = 16
	if n, err := h.AllocStreams(4, []int{0x81}); n != 4 || err != nil {
		t.Fatalf("AllocStreams = %d, %v", n, err)
	}
	tr1, err := h.SubmitBulkStream(0x81, DirectionIn, 1, make([]byte, 8))
	if err != nil {
		t.Fatal(err)
	}
	tr2, err := h.SubmitBulkStream(0x81, DirectionIn, 2, make([]byte, 8))
	if err != nil {
		t.Fatal(err)
	}
	if err := tr1.Cancel(); err != nil {
		t.Fatal(err)
	}
	requireDone(t, tr1, TransferCancelled)
	if tr2.Status() != TransferPending {
		t.Errorf("stream 2 status = %v, want pending", tr2.Status())
	}
	if !slices.Contains(f.callLog(), "abort stream 0 0x81 1") {
		t.Errorf("calls = %q", f.callLog())
	}
}

// AllocStreams frees the streams it already created when a later endpoint
// fails.
func TestAllocStreamsRollback(t *testing.T) {
	f := newFakeDevice()
	h := openFake(t, f)
	if err := h.ClaimInterface(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	in := f.iface(0)
	in.streamsMax = 16
	in.createErr = map[uint8]error{0x02: iokit.ReturnError(iokit.ReturnBusy)}
	if _, err := h.AllocStreams(4, []int{0x81, 0x02}); !errors.Is(err, ErrBusy) {
		t.Fatalf("AllocStreams = %v, want ErrBusy", err)
	}
	want := []string{"create streams 0x81 4", "create streams 0x2 4", "create streams 0x81 0"}
	if got := f.callLog()[1:]; !slices.Equal(got, want) {
		t.Errorf("calls = %q, want %q", got, want)
	}
}

// waitFor polls cond until it holds.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(time.Millisecond)
	}
}
