package usb

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"samuelks.com/usb/internal/ugen"
)

// fakeUgen is a ugenDevice whose transfers stay in flight until complete, a
// cancel, or a stop. It logs the calls that change state.
type fakeUgen struct {
	info      ugen.DeviceInfo
	drivers   []string // by interface index
	matching  []string // drivers the kernel attaches when it looks for one
	alts      []uint8
	errs      map[string]error // by the call's name
	controlFn func(setup [8]byte, data []byte) (int, error)

	mu       sync.Mutex
	log      []string
	inFlight []*ugen.Transfer
}

func (f *fakeUgen) call(name string, args ...any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry := name
	for _, a := range args {
		entry += fmt.Sprintf(" %v", a)
	}
	f.log = append(f.log, entry)
	return f.errs[name]
}

func (f *fakeUgen) wantLog(t *testing.T, want ...string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.log, want) {
		t.Errorf("calls = %q\nwant    %q", f.log, want)
	}
	f.log = nil
}

func (f *fakeUgen) Close() error                   { return f.call("close") }
func (f *fakeUgen) Info() (ugen.DeviceInfo, error) { return f.info, f.errs["info"] }

func (f *fakeUgen) Request(requestType, request byte, value, index uint16, data []byte) (int, error) {
	return f.controlFn(ugen.SetupPacket(requestType, request, value, index, uint16(len(data))), data)
}

func (f *fakeUgen) InterfaceDriver(i uint8) (string, error) { return f.drivers[i], f.errs["driver"] }

func (f *fakeUgen) DetachInterfaceDriver(i uint8) error {
	err := f.call("detach", i)
	if err == nil {
		f.drivers[i] = ""
	}
	return err
}

func (f *fakeUgen) AltSetting(i uint8) (uint8, error) { return f.alts[i], nil }

func (f *fakeUgen) SetAltSetting(i, alt uint8) error {
	err := f.call("setalt", i, alt)
	if err == nil {
		f.alts[i], f.drivers[i] = alt, f.matching[i]
	}
	return err
}

func (f *fakeUgen) SetConfig(index int) error {
	if index < 0 {
		f.info.ConfigNo = 0
	} else {
		f.info.ConfigNo = uint8(index + 1)
	}
	return f.call("setconfig", index)
}

func (f *fakeUgen) Reset() error {
	copy(f.drivers, f.matching)
	return f.call("reset")
}

func (f *fakeUgen) Submit(t *ugen.Transfer) error {
	if err := f.errs["submit"]; err != nil {
		return err
	}
	if t.Endpoint == 0 && f.controlFn != nil {
		var data []byte
		if len(t.Buffers) > 1 {
			data = t.Buffers[1]
		}
		go func() {
			n, err := f.controlFn([8]byte(t.Buffers[0]), data)
			r := ugen.Result{Lengths: []int{8, n}[:len(t.Buffers)]}
			if err != nil {
				r = ugen.Result{Status: ugen.StatusStalled}
			}
			t.Complete(r)
		}()
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inFlight = append(f.inFlight, t)
	return nil
}

func (f *fakeUgen) Cancel(t *ugen.Transfer) error {
	f.end(ugen.Result{Status: ugen.StatusCancelled}, func(o *ugen.Transfer) bool { return o == t })
	return nil
}

func (f *fakeUgen) StopEndpoints(eps []uint8) {
	_ = f.call("stop", eps)
	f.end(ugen.Result{Status: ugen.StatusCancelled}, func(t *ugen.Transfer) bool { return slices.Contains(eps, t.Endpoint) })
}

func (f *fakeUgen) StopTransfers() {
	_ = f.call("stopall")
	f.end(ugen.Result{Status: ugen.StatusCancelled}, func(*ugen.Transfer) bool { return true })
}

// end completes the in-flight transfers that match.
func (f *fakeUgen) end(r ugen.Result, match func(*ugen.Transfer) bool) int {
	f.mu.Lock()
	var done, keep []*ugen.Transfer
	for _, t := range f.inFlight {
		if match(t) {
			done = append(done, t)
		} else {
			keep = append(keep, t)
		}
	}
	f.inFlight = keep
	f.mu.Unlock()
	for _, t := range done {
		t.Complete(r)
	}
	return len(done)
}

// complete finishes the transfer in flight on an endpoint, once there is one.
func (f *fakeUgen) complete(t *testing.T, ep uint8, r ugen.Result) {
	t.Helper()
	for range 5000 {
		if f.end(r, func(t *ugen.Transfer) bool { return t.Endpoint == ep }) != 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("no transfer in flight on %#x", ep)
}

// newFakeUgen returns a fake with two interfaces, numbered 2 and 5 to differ
// from their indexes. Interface 2 has a bulk pair with streams; interface 5 has
// an empty alternate setting and one with isochronous and interrupt endpoints.
func newFakeUgen() (*fakeUgen, *Device) {
	ep := func(addr, attr uint8, companion *EndpointCompanionDescriptor) *EndpointDescriptor {
		return &EndpointDescriptor{EndpointAddress: addr, Attributes: attr, MaxPacketSize: 512, Companion: companion}
	}
	streams := &EndpointCompanionDescriptor{Attributes: 2} // 4 streams
	config := func(value uint8) *ConfigurationDescriptor {
		return &ConfigurationDescriptor{ConfigurationValue: value, NumInterfaces: 2, Interfaces: []*ConfigInterface{
			{AltSettings: []*InterfaceDescriptor{{InterfaceNumber: 2, Endpoints: []*EndpointDescriptor{ep(0x81, 2, streams), ep(0x02, 2, nil)}}}},
			{AltSettings: []*InterfaceDescriptor{
				{InterfaceNumber: 5},
				{InterfaceNumber: 5, AlternateSetting: 3, Endpoints: []*EndpointDescriptor{ep(0x83, 1, nil), ep(0x84, 3, nil)}},
			}},
		}}
	}
	f := &fakeUgen{
		info:     ugen.DeviceInfo{Index: 4, ConfigNo: 1, Speed: ugen.SpeedFull, HubIndex: 1},
		drivers:  []string{"umass0", ""},
		matching: []string{"umass0", ""},
		alts:     []uint8{0, 0},
		errs:     map[string]error{},
	}
	return f, &Device{DevPath: "/dev/ugen0.4", Descriptor: &Descriptor{
		Device:         &DeviceDescriptor{},
		Configurations: []*ConfigurationDescriptor{config(1), config(2)},
	}}
}

func openFake(t *testing.T, f *fakeUgen, d *Device, opts ...OpenOption) *DeviceHandle {
	t.Helper()
	orig := openDevice
	t.Cleanup(func() { openDevice = orig })
	openDevice = func(path string) (ugenDevice, error) {
		if path != d.DevPath {
			t.Errorf("opened %q", path)
		}
		return f, nil
	}
	h, err := d.Open(opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h
}

// openClaimed returns a handle with both interfaces claimed and interface 5 at
// alternate setting 3.
func openClaimed(t *testing.T) (*fakeUgen, *DeviceHandle) {
	t.Helper()
	f, d := newFakeUgen()
	h := openFake(t, f, d, WithAutoDetachKernelDriver())
	ctx := t.Context()
	for _, n := range []int{2, 5} {
		if err := h.ClaimInterface(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.SetInterfaceAltSetting(ctx, 5, 3); err != nil {
		t.Fatal(err)
	}
	f.log = nil
	return f, h
}

func TestClaimAndClose(t *testing.T) {
	f, d := newFakeUgen()
	h := openFake(t, f, d)
	ctx := t.Context()
	if err := h.ClaimInterface(ctx, 2); !errors.Is(err, ErrBusy) {
		t.Errorf("claim with a driver attached = %v, want ErrBusy", err)
	}
	if err := h.ClaimInterface(ctx, 0); err == nil {
		t.Error("claimed an interface that does not exist")
	}
	if err := h.DetachKernelDriverAndClaimInterface(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if err := h.ClaimInterface(ctx, 2); err != nil {
		t.Errorf("second claim: %v", err)
	}
	if err := h.AttachKernelDriver(ctx, 2); !errors.Is(err, ErrBusy) {
		t.Errorf("attach while claimed = %v, want ErrBusy", err)
	}
	f.wantLog(t, "detach 0")

	for range 2 {
		if err := h.Close(); err != nil {
			t.Fatal(err)
		}
	}
	f.wantLog(t, "stop [129 2]", "stopall", "stopall", "setalt 0 0", "close")
	if f.drivers[0] != "umass0" {
		t.Error("Close did not reattach the driver")
	}
	for name, err := range map[string]error{
		"ClaimInterface": h.ClaimInterface(ctx, 2),
		"Reset":          h.Reset(ctx),
		"FreeStreams":    h.FreeStreams([]int{0x81}),
	} {
		if !errors.Is(err, ErrHandleClosed) {
			t.Errorf("%s after Close = %v, want ErrHandleClosed", name, err)
		}
	}
	if _, err := h.ControlTransfer(ctx, 0x80, 0, 0, 0, nil); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("ControlTransfer after Close = %v, want ErrHandleClosed", err)
	}
}

func TestCloseAfterUnplug(t *testing.T) {
	f, h := openClaimed(t)
	f.errs["driver"] = ugen.Errno(unix.ENXIO)
	if err := h.Close(); err != nil {
		t.Errorf("Close = %v, want nil once the device is gone", err)
	}
}

func TestDetachAttach(t *testing.T) {
	f, d := newFakeUgen()
	h := openFake(t, f, d)
	ctx := t.Context()
	if err := h.DetachKernelDriver(ctx, 5); err != nil { // none attached
		t.Fatal(err)
	}
	if err := h.DetachKernelDriver(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if err := h.AttachKernelDriver(ctx, 2); err != nil {
		t.Fatal(err)
	}
	f.wantLog(t, "detach 0", "stopall", "setalt 0 0")
	if err := h.AttachKernelDriver(ctx, 5); err == nil {
		t.Error("no error though no driver matched")
	}
	f.wantLog(t, "setalt 1 0")
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	f.wantLog(t, "stopall", "close")

	f.errs["detach"] = ugen.Errno(unix.EPERM)
	h = openFake(t, f, d, WithAutoDetachKernelDriver())
	if err := h.ClaimInterface(ctx, 2); !errors.Is(err, ErrAccess) {
		t.Errorf("claim without permission to detach = %v, want ErrAccess", err)
	}
}

func TestSetInterfaceAltSetting(t *testing.T) {
	f, h := openClaimed(t)
	ctx := t.Context()
	tr, err := h.SubmitInterrupt(4, DirectionIn, make([]byte, 8))
	if err != nil {
		t.Fatal(err)
	}
	f.matching[1] = "uaudio0"
	if err := h.SetInterfaceAltSetting(ctx, 5, 0); err != nil {
		t.Fatal(err)
	}
	f.wantLog(t, "stop [131 132]", "setalt 1 0", "detach 1")
	if _, err := tr.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("transfer on the old setting = %v", err)
	}
	if _, err := h.SubmitInterrupt(4, DirectionIn, make([]byte, 8)); err == nil {
		t.Error("submitted on an endpoint of the old setting")
	}
	if err := h.SetInterfaceAltSetting(ctx, 5, 1); err == nil {
		t.Error("selected a setting that does not exist")
	}
	if err := h.ReleaseInterface(ctx, 5); err != nil {
		t.Fatal(err)
	}
	if err := h.SetInterfaceAltSetting(ctx, 5, 3); err == nil {
		t.Error("changed an unclaimed interface")
	}
}

func TestSetConfigurationAndReset(t *testing.T) {
	f, h := openClaimed(t)
	ctx := t.Context()
	if err := h.SetConfiguration(ctx, 2); err == nil {
		t.Error("changed the configuration while interfaces are claimed")
	}
	if err := h.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.ifaces) != 0 || len(h.detached) != 0 {
		t.Errorf("after Reset: claimed %v, detached %v", h.ifaces, h.detached)
	}
	f.log = nil
	if err := h.SetConfiguration(ctx, 2); err != nil {
		t.Fatal(err)
	}
	f.wantLog(t, "stopall", "setconfig 1")
	if n, err := h.ActiveConfiguration(ctx); n != 2 || err != nil {
		t.Errorf("ActiveConfiguration = (%d, %v)", n, err)
	}
	if err := h.SetConfiguration(ctx, 7); !errors.Is(err, ErrConfigNotFound) {
		t.Errorf("unknown configuration = %v, want ErrConfigNotFound", err)
	}
	if err := h.SetConfiguration(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if err := h.ClaimInterface(ctx, 2); err == nil {
		t.Error("claimed an interface of an unconfigured device")
	}
}

func TestBulkResults(t *testing.T) {
	f, h := openClaimed(t)
	tests := []struct {
		name   string
		result ugen.Result
		n      int
		status TransferStatus
		err    error
	}{
		{"complete", ugen.Result{Lengths: []int{8}}, 8, TransferCompleted, nil},
		{"short", ugen.Result{Lengths: []int{5}}, 5, TransferCompleted, nil},
		{"stall", ugen.Result{Status: ugen.StatusStalled}, 0, TransferStall, ErrTransferStall},
		{"timeout", ugen.Result{Status: ugen.StatusTimeout}, 0, TransferTimedOut, ErrTimeout},
		{"other", ugen.Result{Status: ugen.StatusIOError}, 0, TransferError, ugenStatusError(ugen.StatusIOError)},
		{"unplugged", ugen.Result{Status: ugen.StatusCancelled, NoDevice: true}, 0, TransferNoDevice, ErrNoDevice},
		{"refused", ugen.Result{Err: unix.EIO, Lengths: []int{3}}, 3, TransferError, unix.EIO},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr, err := h.SubmitBulk(1, DirectionIn, make([]byte, 8))
			if err != nil {
				t.Fatal(err)
			}
			if s := tr.Status(); s != TransferPending {
				t.Errorf("status in flight = %v", s)
			}
			f.complete(t, 0x81, tt.result)
			n, err := tr.Wait(t.Context())
			if n != tt.n || !errors.Is(err, tt.err) || tr.Status() != tt.status {
				t.Errorf("got (%d, %v) %v, want (%d, %v) %v", n, err, tr.Status(), tt.n, tt.err, tt.status)
			}
		})
	}

	tr, err := h.SubmitBulk(1, DirectionIn, make([]byte, 8), WithShortNotOK())
	if err != nil {
		t.Fatal(err)
	}
	f.complete(t, 0x81, ugen.Result{Lengths: []int{5}})
	if n, err := tr.Wait(t.Context()); n != 5 || !errors.Is(err, ErrShortTransfer) {
		t.Errorf("WithShortNotOK = (%d, %v), want 5 and ErrShortTransfer", n, err)
	}
}

func TestSyncTransferEnds(t *testing.T) {
	_, h := openClaimed(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, err := h.BulkTransfer(ctx, 1, DirectionIn, make([]byte, 8)); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("BulkTransfer = %v, want DeadlineExceeded", err)
	}
	if _, err := h.InterruptTransfer(ctx, 4, DirectionIn, make([]byte, 8)); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("InterruptTransfer with a finished ctx = %v", err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, err := h.ControlTransfer(ctx, 0x80, 0, 0, 0, make([]byte, 2)); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("ControlTransfer = %v, want DeadlineExceeded", err)
	}

	// Close ends a transfer with no deadline.
	errc := make(chan error, 1)
	tr, err := h.SubmitBulk(2, DirectionOut, make([]byte, 8))
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, err := tr.Wait(context.Background()); errc <- err }()
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-errc; !errors.Is(err, ErrHandleClosed) {
		t.Errorf("transfer ended by Close = %v, want ErrHandleClosed", err)
	}
}

func TestSubmitValidation(t *testing.T) {
	f, h := openClaimed(t)
	buf := make([]byte, 8)
	for name, submit := range map[string]func() error{
		"direction mismatch": func() error { _, err := h.SubmitBulk(0x81, DirectionOut, buf); return err },
		"unknown endpoint":   func() error { _, err := h.SubmitBulk(7, DirectionIn, buf); return err },
		"bulk on iso":        func() error { _, err := h.SubmitBulk(3, DirectionIn, buf); return err },
		"iso on bulk":        func() error { _, err := h.SubmitIso(1, DirectionIn, buf, []int{8}); return err },
		"iso overrun":        func() error { _, err := h.SubmitIso(3, DirectionIn, buf, []int{9}); return err },
		"iso packets":        func() error { _, err := h.SubmitIso(3, DirectionIn, buf, make([]int, 121)); return err },
		"control length": func() error {
			_, err := h.ControlTransfer(t.Context(), 0x80, 0, 0, 0, make([]byte, 1<<16))
			return err
		},
	} {
		if submit() == nil {
			t.Errorf("%s: no error", name)
		}
	}
	f.errs["submit"] = ErrBusy
	if _, err := h.SubmitBulk(1, DirectionIn, buf); !errors.Is(err, ErrBusy) {
		t.Errorf("refused submit = %v, want ErrBusy", err)
	}
}

func TestControlTransfer(t *testing.T) {
	f, d := newFakeUgen()
	var got [8]byte
	f.controlFn = func(setup [8]byte, data []byte) (int, error) {
		got = setup
		if setup[1] == 0xff {
			return 0, errors.New("stall")
		}
		return copy(data, "abc"), nil
	}
	for _, rootHub := range []bool{false, true} {
		f.info.HubIndex = 1
		if rootHub {
			f.info.HubIndex = 0
		}
		h := openFake(t, f, d)
		buf := make([]byte, 5)
		n, err := h.ControlTransfer(t.Context(), 0x80, 6, 0x0102, 0x0304, buf)
		if n != 3 || err != nil || string(buf[:3]) != "abc" {
			t.Errorf("root hub %v: ControlTransfer = (%d, %v) %q", rootHub, n, err, buf)
		}
		if want := [8]byte{0x80, 6, 2, 1, 4, 3, 5, 0}; got != want {
			t.Errorf("setup = % x, want % x", got, want)
		}
		if n, err := h.ControlTransfer(t.Context(), 0, 9, 1, 0, nil); n != 0 || err != nil {
			t.Errorf("no data stage: (%d, %v)", n, err)
		}
		if _, err := h.ControlTransfer(t.Context(), 0x80, 0xff, 0, 0, buf); err == nil {
			t.Error("no error for a stalled request")
		}
	}
}

func TestClearHalt(t *testing.T) {
	f, h := openClaimed(t)
	var got [8]byte
	f.controlFn = func(setup [8]byte, _ []byte) (int, error) { got = setup; return 0, nil }
	if err := h.ClearHalt(t.Context(), 0x81); err != nil {
		t.Fatal(err)
	}
	if want := [8]byte{2, 1, 0, 0, 0x81}; got != want {
		t.Errorf("setup = % x, want % x", got, want)
	}
	if err := h.ResetEndpoint(t.Context(), 0x07); err == nil {
		t.Error("cleared an endpoint that is not claimed")
	}
}

func TestIsoResults(t *testing.T) {
	f, h := openClaimed(t)
	buf := []byte("aaaabbbbcc")
	tr, err := h.SubmitIso(3, DirectionIn, buf, []int{4, 4, 2})
	if err != nil {
		t.Fatal(err)
	}
	f.complete(t, 0x83, ugen.Result{Lengths: []int{4, 0, 1}})
	if err := tr.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []IsoPacket{
		{Length: 4, ActualLength: 4, Status: TransferCompleted},
		{Length: 4, Status: TransferCompleted},
		{Length: 2, ActualLength: 1, Status: TransferCompleted},
	}
	if got := tr.Packets(); !slices.Equal(got, want) {
		t.Errorf("packets = %+v, want %+v", got, want)
	}
	if b := tr.PacketBuffer(2); string(b) != "cc" {
		t.Errorf("PacketBuffer(2) = %q", b)
	}
	tr, err = h.SubmitIso(3, DirectionIn, buf, []int{4})
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.Cancel(); err != nil {
		t.Fatal(err)
	}
	if err := tr.Wait(t.Context()); !errors.Is(err, context.Canceled) || tr.Packets()[0].Status != TransferCancelled {
		t.Errorf("cancelled: %v, %+v", err, tr.Packets())
	}
}

func TestStreams(t *testing.T) {
	orig := streamsEnabled
	defer func() { streamsEnabled = orig }()
	f, h := openClaimed(t)
	streamsEnabled = func() bool { return false }
	if _, err := h.AllocStreams(4, []int{0x81}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("AllocStreams with streams off = %v, want ErrUnsupported", err)
	}
	streamsEnabled = func() bool { return true }
	for _, eps := range [][]int{nil, {0x02}, {0x84}, {0x85}, {0x181}} {
		if _, err := h.AllocStreams(4, eps); err == nil {
			t.Errorf("AllocStreams on %#x succeeded", eps)
		}
	}
	if _, err := h.SubmitBulkStream(1, DirectionIn, 1, nil); err == nil {
		t.Error("submitted on a stream that is not allocated")
	}
	if n, err := h.AllocStreams(16, []int{0x81}); n != 4 || err != nil {
		t.Fatalf("AllocStreams = (%d, %v), want the endpoint's 4", n, err)
	}
	for _, id := range []uint32{0, 5} {
		if _, err := h.SubmitBulkStream(1, DirectionIn, id, nil); err == nil {
			t.Errorf("submitted on stream %d of 4", id)
		}
	}
	tr, err := h.SubmitBulkStream(1, DirectionIn, 4, make([]byte, 8))
	if err != nil {
		t.Fatal(err)
	}
	if id := f.inFlight[0].Stream; id != 4 {
		t.Errorf("stream = %d, want 4", id)
	}
	if err := h.FreeStreams([]int{0x81}); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Wait(t.Context()); !errors.Is(err, context.Canceled) {
		t.Errorf("transfer after FreeStreams = %v", err)
	}
	if err := h.FreeStreams([]int{0x81}); err == nil {
		t.Error("freed streams twice")
	}
}

func TestQueries(t *testing.T) {
	f, d := newFakeUgen()
	f.info.Bus, f.info.Class = 1, classHub
	f.controlFn = func(_ [8]byte, data []byte) (int, error) { return copy(data, []byte{9, 0x29, 3}), nil }
	h := openFake(t, f, d)
	ctx := t.Context()
	if s, err := h.Speed(ctx); s != SpeedFull || err != nil {
		t.Errorf("Speed = (%v, %v)", s, err)
	}
	if ci, err := h.ConnectInfo(ctx); ci != (ConnectInfo{DevNum: 4}) || err != nil {
		t.Errorf("ConnectInfo = (%+v, %v)", ci, err)
	}
	if drv, err := h.KernelDriver(ctx, 2); drv != "umass0" || err != nil {
		t.Errorf("KernelDriver = (%q, %v)", drv, err)
	}
	if c, err := h.Capabilities(ctx); c != CapNoPacketSizeLim || err != nil {
		t.Errorf("Capabilities = (%#x, %v)", c, err)
	}
	orig := busDevices
	defer func() { busDevices = orig }()
	busDevices = func(bus uint8) ([]ugen.DeviceInfo, error) {
		if bus != 1 {
			t.Errorf("bus = %d", bus)
		}
		return []ugen.DeviceInfo{{Index: 7, HubIndex: 4, HubPort: 2}, {Index: 8, HubIndex: 1, HubPort: 1}, {Index: 9, HubIndex: 4, HubPort: 200}}, nil
	}
	if hub, err := h.HubPortInfo(ctx); err != nil || hub.NumPorts != 3 || !slices.Equal(hub.Ports, []byte{0, 7, 0}) {
		t.Errorf("HubPortInfo = (%+v, %v)", hub, err)
	}
	f.info.Class = 0
	if _, err := h.HubPortInfo(ctx); err == nil {
		t.Error("HubPortInfo succeeded on a device that is not a hub")
	}
}

func TestUnsupported(t *testing.T) {
	f, d := newFakeUgen()
	h := openFake(t, f, d)
	ctx := t.Context()
	_, allocErr := h.AllocDMABuffer(1)
	for name, err := range map[string]error{
		"ClaimPort":      h.ClaimPort(ctx, 1),
		"ReleasePort":    h.ReleasePort(ctx, 1),
		"DropPrivileges": h.DropPrivileges(ctx, 0),
		"AllocDMABuffer": allocErr,
		"FreeDMABuffer":  h.FreeDMABuffer(nil),
	} {
		if !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s = %v, want ErrUnsupported", name, err)
		}
	}
}
