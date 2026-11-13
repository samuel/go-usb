package usb

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
	"samuelks.com/usb/internal/usbfs"
)

// fakeDevice is a usbDevice that records the calls made to it and allows error
// injection, so handle bookkeeping can be tested without hardware.
type fakeDevice struct {
	ops []string

	releaseErr map[int]error
	attachErr  map[int]error
	// releaseKills makes ReleaseInterface complete pending URBs with
	// -ESHUTDOWN, as the kernel kills an interface's URBs on release.
	releaseKills bool
	closeErr     error
	speed        usbfs.USBFSSpeed
	caps         uint32
	driver       string
	driverErr    error

	// device-management fakery
	connectDevNum   uint32
	connectLowSpeed bool
	hubPorts        []byte
	// controlFn, if set, services control URBs, for feeding canned descriptor
	// responses; otherwise a control URB completes with its full length. An
	// error completes the URB with that errno, or -EPIPE (a stall).
	controlFn func(requestType, request byte, value, index uint16, data []byte) (int, error)

	// h is the handle under test, set by newTestHandle, so SubmitURB can find
	// the submitting Transfer's buffer. SubmitURB runs with h.amu held.
	h *DeviceHandle
	// autoComplete completes every bulk or interrupt URB with its full length,
	// on another goroutine as the real poller would.
	autoComplete bool
	// pmu guards pending, the URBs submitted and not yet completed.
	pmu     sync.Mutex
	pending map[*usbfs.URB]bool

	// async state
	onComplete func(*usbfs.URB)
	submitted  []*usbfs.URB
	submitErr  error
	discardErr error
	// discardCompletes makes DiscardURB drive the completion with -ECONNRESET, as
	// the kernel reaping a discarded URB would.
	discardCompletes bool

	// stream state
	allocStreamsRet int
	allocStreamsNum uint32
	allocStreamsEPs []byte
	freeStreamsEPs  []byte

	// DMA buffer state
	mmapErr     error // injected to exercise the fallback path
	mmapLen     int
	munmapCalls int
}

func (f *fakeDevice) AllocStreams(numStreams uint32, endpoints []byte) (int, error) {
	f.record("allocstreams")
	f.allocStreamsNum = numStreams
	f.allocStreamsEPs = endpoints
	return f.allocStreamsRet, nil
}

func (f *fakeDevice) FreeStreams(endpoints []byte) error {
	f.record("freestreams")
	f.freeStreamsEPs = endpoints
	return nil
}

func (f *fakeDevice) StartAsync(onComplete func(*usbfs.URB)) error {
	f.record("startasync")
	f.onComplete = onComplete
	return nil
}

func (f *fakeDevice) SubmitURB(u *usbfs.URB) error {
	f.record("submit")
	if f.submitErr != nil {
		return f.submitErr
	}
	f.submitted = append(f.submitted, u)
	f.pmu.Lock()
	if f.pending == nil {
		f.pending = map[*usbfs.URB]bool{}
	}
	f.pending[u] = true
	f.pmu.Unlock()
	switch {
	case u.Type == usbfs.URBTypeControl:
		status, n := f.serviceControl(u)
		go f.complete(u, status, n)
	case f.autoComplete && (u.Type == usbfs.URBTypeBulk || u.Type == usbfs.URBTypeInterrupt):
		go f.complete(u, 0, u.BufferLength)
	}
	return nil
}

// serviceControl runs a control URB through controlFn, returning the URB
// status and data-stage length.
func (f *fakeDevice) serviceControl(u *usbfs.URB) (status, n int32) {
	// The caller, register, holds h.amu, so the map is safe to read.
	buf := f.h.transfers[u.UserContext].(*Transfer).buf
	setup, data := buf[:controlSetupSize], buf[controlSetupSize:]
	if f.controlFn == nil {
		return 0, int32(len(data))
	}
	got, err := f.controlFn(setup[0], setup[1],
		binary.LittleEndian.Uint16(setup[2:]), binary.LittleEndian.Uint16(setup[4:]), data)
	if err != nil {
		if errno, ok := errors.AsType[unix.Errno](err); ok {
			return -int32(errno), 0
		}
		return -int32(unix.EPIPE), 0
	}
	return 0, int32(got)
}

func (f *fakeDevice) DiscardURB(u *usbfs.URB) error {
	f.record("discard")
	if f.discardErr != nil {
		return f.discardErr
	}
	if f.discardCompletes {
		// Model the real poller: the discarded URB completes on another
		// goroutine, never reentrantly from DiscardURB, which would deadlock
		// against a Cancel holding the transfer mutex.
		go f.complete(u, -int32(unix.ECONNRESET), 0)
	}
	return nil
}

func (f *fakeDevice) MmapBuffer(length int) ([]byte, error) {
	f.record("mmap")
	if f.mmapErr != nil {
		return nil, f.mmapErr
	}
	f.mmapLen = length
	return make([]byte, length), nil
}

func (f *fakeDevice) MunmapBuffer(b []byte) error {
	f.record("munmap")
	f.munmapCalls++
	return nil
}

// complete simulates the poller reaping a submitted URB, setting the result
// fields and invoking the registered completion callback.
func (f *fakeDevice) complete(u *usbfs.URB, status, actualLen int32) {
	f.pmu.Lock()
	delete(f.pending, u)
	f.pmu.Unlock()
	u.Status = status
	u.ActualLength = actualLen
	if f.onComplete != nil {
		f.onComplete(u)
	}
}

func (f *fakeDevice) record(s string) { f.ops = append(f.ops, s) }

// Close completes every pending URB with -ECONNRESET, as the real DeviceDesc
// does once the kernel has released them.
func (f *fakeDevice) Close() error {
	f.record("close")
	f.completePending(-int32(unix.ECONNRESET))
	return f.closeErr
}

// completePending completes every pending URB with status.
func (f *fakeDevice) completePending(status int32) {
	f.pmu.Lock()
	pending := make([]*usbfs.URB, 0, len(f.pending))
	for u := range f.pending {
		pending = append(pending, u)
	}
	f.pmu.Unlock()
	for _, u := range pending {
		f.complete(u, status, 0)
	}
}

func (f *fakeDevice) ClaimInterface(_ context.Context, n int) error {
	f.record(fmt.Sprintf("claim:%d", n))
	return nil
}

func (f *fakeDevice) ReleaseInterface(_ context.Context, n int) error {
	f.record(fmt.Sprintf("release:%d", n))
	if f.releaseKills {
		f.completePending(-int32(unix.ESHUTDOWN))
	}
	return f.releaseErr[n]
}

func (f *fakeDevice) DetachKernelDriverAndClaimInterface(_ context.Context, n int) error {
	f.record(fmt.Sprintf("detachclaim:%d", n))
	return nil
}

func (f *fakeDevice) AttachKernelDriver(_ context.Context, n int) error {
	f.record(fmt.Sprintf("attach:%d", n))
	return f.attachErr[n]
}

func (f *fakeDevice) DetachKernelDriver(_ context.Context, n int) error {
	f.record(fmt.Sprintf("detach:%d", n))
	return nil
}

func (f *fakeDevice) ResetDevice(_ context.Context) error {
	f.record("reset")
	return nil
}

func (f *fakeDevice) ClaimPort(_ context.Context, port int) error {
	f.record(fmt.Sprintf("claimport:%d", port))
	return nil
}

func (f *fakeDevice) ReleasePort(_ context.Context, port int) error {
	f.record(fmt.Sprintf("releaseport:%d", port))
	return nil
}

func (f *fakeDevice) ConnectInfo(_ context.Context) (uint32, bool, error) {
	f.record("connectinfo")
	return f.connectDevNum, f.connectLowSpeed, nil
}

func (f *fakeDevice) HubPortInfo(_ context.Context) (int, []byte, error) {
	f.record("hubportinfo")
	return len(f.hubPorts), f.hubPorts, nil
}

func (f *fakeDevice) DropPrivileges(_ context.Context, mask uint32) error {
	f.record(fmt.Sprintf("dropprivileges:%#x", mask))
	return nil
}

func (f *fakeDevice) SetInterfaceAlt(iface, alt int) error {
	f.record(fmt.Sprintf("setalt:%d:%d", iface, alt))
	return nil
}

func (f *fakeDevice) SetConfiguration(_ context.Context, c int) error {
	f.record(fmt.Sprintf("setconfig:%d", c))
	return nil
}

func (f *fakeDevice) Driver(ifno int) (string, error) {
	f.record(fmt.Sprintf("driver:%d", ifno))
	return f.driver, f.driverErr
}

func (f *fakeDevice) Capabilities(_ context.Context) (uint32, error) {
	f.record("caps")
	return f.caps, nil
}

func (f *fakeDevice) Speed(_ context.Context) (usbfs.USBFSSpeed, error) {
	f.record("speed")
	return f.speed, nil
}

func (f *fakeDevice) ClearHalt(_ context.Context, ep int) error {
	f.record(fmt.Sprintf("clearhalt:%d", ep))
	return nil
}

func (f *fakeDevice) ResetEndpoint(_ context.Context, ep int) error {
	f.record(fmt.Sprintf("resetep:%d", ep))
	return nil
}

func newTestHandle(desc usbDevice, autoDetach bool) *DeviceHandle {
	h := &DeviceHandle{
		desc:       desc,
		autoDetach: autoDetach,
		claimed:    map[int]struct{}{},
		detached:   map[int]struct{}{},
		transfers:  map[uintptr]completer{},
	}
	if f, ok := desc.(*fakeDevice); ok {
		f.h = h
	}
	return h
}

func containsOp(ops []string, want string) bool {
	return slices.Contains(ops, want)
}

func mustClaim(t *testing.T, h *DeviceHandle, n int) {
	t.Helper()
	if err := h.ClaimInterface(context.Background(), n); err != nil {
		t.Fatalf("ClaimInterface(%d): %v", n, err)
	}
}

func TestClaimInterfaceTracksClaimed(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	mustClaim(t, h, 3)
	if !containsOp(fake.ops, "claim:3") {
		t.Errorf("expected claim:3, ops=%v", fake.ops)
	}
	if _, ok := h.claimed[3]; !ok {
		t.Error("expected iface 3 in claimed")
	}
	if len(h.detached) != 0 {
		t.Errorf("expected detached empty, got %v", h.detached)
	}
}

func TestClaimInterfaceAutoDetachTracksBoth(t *testing.T) {
	fake := &fakeDevice{driver: "usbhid"}
	h := newTestHandle(fake, true)
	mustClaim(t, h, 1)
	if !containsOp(fake.ops, "detachclaim:1") {
		t.Errorf("expected detachclaim:1, ops=%v", fake.ops)
	}
	if containsOp(fake.ops, "claim:1") {
		t.Errorf("auto-detach should not call plain claim, ops=%v", fake.ops)
	}
	if _, ok := h.claimed[1]; !ok {
		t.Error("expected iface 1 in claimed")
	}
	if _, ok := h.detached[1]; !ok {
		t.Error("expected iface 1 in detached")
	}
}

func TestDetachAndClaimTracksBoth(t *testing.T) {
	fake := &fakeDevice{driver: "usbhid"}
	h := newTestHandle(fake, false)
	if err := h.DetachKernelDriverAndClaimInterface(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.claimed[2]; !ok {
		t.Error("expected iface 2 claimed")
	}
	if _, ok := h.detached[2]; !ok {
		t.Error("expected iface 2 detached")
	}
}

// TestDetachRecordedOnlyForBoundDriver checks that a detach is recorded, and so
// reversed on Close, only when a driver other than usbfs was bound. Reattaching
// an interface that had no driver would make the kernel bind one the user may
// have deliberately unbound.
func TestDetachRecordedOnlyForBoundDriver(t *testing.T) {
	cases := []struct {
		name       string
		driver     string
		driverErr  error
		wantDetach bool
	}{
		{"bound kernel driver", "usbhid", nil, true},
		{"no driver", "", nil, false},
		{"already usbfs", "usbfs", nil, false},
		{"driver query failed", "", errors.New("boom"), false},
	}
	for _, tc := range cases {
		fake := &fakeDevice{driver: tc.driver, driverErr: tc.driverErr}
		h := newTestHandle(fake, true)
		mustClaim(t, h, 0)
		if _, got := h.detached[0]; got != tc.wantDetach {
			t.Errorf("%s: detached recorded = %v, want %v", tc.name, got, tc.wantDetach)
		}
		if err := h.Close(); err != nil {
			t.Fatal(err)
		}
		if got := containsOp(fake.ops, "attach:0"); got != tc.wantDetach {
			t.Errorf("%s: Close reattached = %v, want %v (ops=%v)", tc.name, got, tc.wantDetach, fake.ops)
		}
	}
}

func TestReleaseClearsClaimed(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	mustClaim(t, h, 0)
	if err := h.ReleaseInterface(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.claimed[0]; ok {
		t.Error("expected iface 0 removed from claimed")
	}
}

func TestAttachClearsDetached(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	if err := h.DetachKernelDriverAndClaimInterface(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if err := h.AttachKernelDriver(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.detached[1]; ok {
		t.Error("expected iface 1 removed from detached")
	}
}

func TestCloseReleasesThenReattachesThenCloses(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, true)
	mustClaim(t, h, 0)
	mustClaim(t, h, 1)
	if err := h.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	lastRelease, firstAttach, closeIdx := -1, len(fake.ops), -1
	for i, op := range fake.ops {
		switch {
		case strings.HasPrefix(op, "release:"):
			lastRelease = i
		case strings.HasPrefix(op, "attach:"):
			if i < firstAttach {
				firstAttach = i
			}
		case op == "close":
			closeIdx = i
		}
	}
	if lastRelease > firstAttach {
		t.Errorf("all releases must precede all reattaches; ops=%v", fake.ops)
	}
	if closeIdx != len(fake.ops)-1 {
		t.Errorf("close must be the final op; ops=%v", fake.ops)
	}
	if len(h.claimed) != 0 || len(h.detached) != 0 {
		t.Errorf("expected sets emptied after close; claimed=%v detached=%v", h.claimed, h.detached)
	}
}

func TestCloseJoinsErrorsAndStillCloses(t *testing.T) {
	wantErr := errors.New("boom")
	fake := &fakeDevice{releaseErr: map[int]error{0: wantErr}}
	h := newTestHandle(fake, false)
	mustClaim(t, h, 0)
	mustClaim(t, h, 1)

	err := h.Close()
	if err == nil {
		t.Fatal("expected error from Close")
	}
	if !errors.Is(err, wantErr) {
		t.Errorf("Close error = %v, want it to wrap %v", err, wantErr)
	}
	if !containsOp(fake.ops, "close") {
		t.Error("expected device to still be closed despite release error")
	}
	if _, ok := h.claimed[0]; !ok {
		t.Error("iface 0 should remain claimed after its release failed")
	}
	if _, ok := h.claimed[1]; ok {
		t.Error("iface 1 should be removed after successful release")
	}
}

func TestCloseIdempotent(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	closes := 0
	for _, op := range fake.ops {
		if op == "close" {
			closes++
		}
	}
	if closes != 1 {
		t.Errorf("expected underlying Close called once, got %d", closes)
	}
}

func TestUseAfterClose(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := h.ClaimInterface(ctx, 0); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("ClaimInterface after close = %v, want ErrHandleClosed", err)
	}
	if _, err := h.ControlTransfer(ctx, 0, 0, 0, 0, nil); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("ControlTransfer after close = %v, want ErrHandleClosed", err)
	}
	if _, err := h.BulkTransfer(ctx, 1, DirectionIn, make([]byte, 4)); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("BulkTransfer after close = %v, want ErrHandleClosed", err)
	}
	if _, err := h.InterruptTransfer(ctx, 1, DirectionIn, make([]byte, 4)); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("InterruptTransfer after close = %v, want ErrHandleClosed", err)
	}
	if err := h.ClearHalt(ctx, 0x81); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("ClearHalt after close = %v, want ErrHandleClosed", err)
	}
	if err := h.ResetEndpoint(ctx, 0x81); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("ResetEndpoint after close = %v, want ErrHandleClosed", err)
	}
}

func TestTransfersAndEndpointOps(t *testing.T) {
	fake := &fakeDevice{autoComplete: true}
	h := newTestHandle(fake, false)
	ctx := context.Background()

	// Interrupt transfers submit a bulk URB, which the kernel turns into an
	// interrupt URB on an interrupt endpoint.
	if n, err := h.InterruptTransfer(ctx, 0x81, DirectionIn, make([]byte, 8)); err != nil || n != 8 {
		t.Fatalf("InterruptTransfer = (%d, %v), want (8, nil)", n, err)
	}
	if len(fake.submitted) != 1 || fake.submitted[0].Type != usbfs.URBTypeBulk || fake.submitted[0].Endpoint != 0x81 {
		t.Errorf("InterruptTransfer should submit a bulk URB on 0x81, submitted=%v", fake.submitted)
	}
	if err := h.ClearHalt(ctx, 0x81); err != nil {
		t.Fatal(err)
	}
	if !containsOp(fake.ops, "clearhalt:129") {
		t.Errorf("expected clearhalt:129, ops=%v", fake.ops)
	}
	if err := h.ResetEndpoint(ctx, 0x02); err != nil {
		t.Fatal(err)
	}
	if !containsOp(fake.ops, "resetep:2") {
		t.Errorf("expected resetep:2, ops=%v", fake.ops)
	}
}

func TestDetachKernelDriverTracksDetachedForReattach(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	if err := h.DetachKernelDriver(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	if !containsOp(fake.ops, "detach:2") {
		t.Errorf("expected detach:2, ops=%v", fake.ops)
	}
	if _, ok := h.detached[2]; !ok {
		t.Error("expected iface 2 in detached so Close reattaches it")
	}
	if _, ok := h.claimed[2]; ok {
		t.Error("DetachKernelDriver must not claim the interface")
	}
	if err := h.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !containsOp(fake.ops, "attach:2") {
		t.Errorf("expected Close to reattach detached driver, ops=%v", fake.ops)
	}
}

func TestDeviceManagementOps(t *testing.T) {
	fake := &fakeDevice{
		connectDevNum:   7,
		connectLowSpeed: true,
		hubPorts:        []byte{0, 4, 0},
	}
	h := newTestHandle(fake, false)
	ctx := context.Background()

	if err := h.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	if !containsOp(fake.ops, "reset") {
		t.Errorf("expected reset, ops=%v", fake.ops)
	}

	if err := h.ClaimPort(ctx, 3); err != nil {
		t.Fatal(err)
	}
	if err := h.ReleasePort(ctx, 3); err != nil {
		t.Fatal(err)
	}
	if !containsOp(fake.ops, "claimport:3") || !containsOp(fake.ops, "releaseport:3") {
		t.Errorf("expected claimport:3 and releaseport:3, ops=%v", fake.ops)
	}

	ci, err := h.ConnectInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ci.DevNum != 7 || !ci.LowSpeed {
		t.Errorf("ConnectInfo = %+v, want {DevNum:7 LowSpeed:true}", ci)
	}

	hpi, err := h.HubPortInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if hpi.NumPorts != 3 || !slices.Equal(hpi.Ports, []byte{0, 4, 0}) {
		t.Errorf("HubPortInfo = %+v, want {NumPorts:3 Ports:[0 4 0]}", hpi)
	}

	if err := h.DropPrivileges(ctx, 0x3); err != nil {
		t.Fatal(err)
	}
	if !containsOp(fake.ops, "dropprivileges:0x3") {
		t.Errorf("expected dropprivileges:0x3, ops=%v", fake.ops)
	}
}

func TestDeviceManagementUseAfterClose(t *testing.T) {
	fake := &fakeDevice{}
	h := newTestHandle(fake, false)
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := h.Reset(ctx); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("Reset after close = %v, want ErrHandleClosed", err)
	}
	if err := h.DetachKernelDriver(ctx, 0); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("DetachKernelDriver after close = %v, want ErrHandleClosed", err)
	}
	if err := h.ClaimPort(ctx, 1); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("ClaimPort after close = %v, want ErrHandleClosed", err)
	}
	if err := h.ReleasePort(ctx, 1); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("ReleasePort after close = %v, want ErrHandleClosed", err)
	}
	if _, err := h.ConnectInfo(ctx); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("ConnectInfo after close = %v, want ErrHandleClosed", err)
	}
	if _, err := h.HubPortInfo(ctx); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("HubPortInfo after close = %v, want ErrHandleClosed", err)
	}
	if err := h.DropPrivileges(ctx, ^uint32(0)); !errors.Is(err, ErrHandleClosed) {
		t.Errorf("DropPrivileges after close = %v, want ErrHandleClosed", err)
	}
}

func TestSpeedCast(t *testing.T) {
	fake := &fakeDevice{speed: usbfs.USBFSSpeedHigh}
	h := newTestHandle(fake, false)
	s, err := h.Speed(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s != SpeedHigh {
		t.Errorf("Speed = %v, want SpeedHigh", s)
	}
}

func TestFindByVIDPID(t *testing.T) {
	grand := &Device{VendorID: 0x1111, ProductID: 0x2222}
	child := &Device{VendorID: 0x3333, ProductID: 0x4444, Children: []*Device{grand}}
	root := &Device{VendorID: 0x5555, ProductID: 0x6666, Children: []*Device{child}}
	devs := []*Device{root}

	tests := []struct {
		vid, pid uint16
		want     *Device
	}{
		{0x5555, 0x6666, root},
		{0x3333, 0x4444, child},
		{0x1111, 0x2222, grand},
		{0xdead, 0xbeef, nil},
	}
	for _, tt := range tests {
		if got := findByVIDPID(devs, tt.vid, tt.pid); got != tt.want {
			t.Errorf("findByVIDPID(%04x:%04x) = %p, want %p", tt.vid, tt.pid, got, tt.want)
		}
	}
}

func TestDeviceOpenEmptyDevPath(t *testing.T) {
	d := &Device{}
	if _, err := d.Open(); err == nil {
		t.Fatal("expected error opening device with empty DevPath")
	}
}

func TestDeviceOpenSeam(t *testing.T) {
	fake := &fakeDevice{}
	orig := openDevice
	defer func() { openDevice = orig }()

	var gotPath string
	openDevice = func(path string) (usbDevice, error) {
		gotPath = path
		return fake, nil
	}
	d := &Device{DevPath: "/dev/bus/usb/001/002"}
	h, err := d.Open(WithAutoDetachKernelDriver())
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != d.DevPath {
		t.Errorf("openDevice called with %q, want %q", gotPath, d.DevPath)
	}
	if !h.autoDetach {
		t.Error("expected autoDetach to be set by WithAutoDetachKernelDriver")
	}
	if h.Device() != d {
		t.Error("expected Device() to return the source device")
	}
	mustClaim(t, h, 0)
	if !containsOp(fake.ops, "detachclaim:0") {
		t.Errorf("expected claim to route through detach-and-claim, ops=%v", fake.ops)
	}
}

func TestDeviceOpenError(t *testing.T) {
	orig := openDevice
	defer func() { openDevice = orig }()
	wantErr := errors.New("permission denied")
	openDevice = func(string) (usbDevice, error) { return nil, wantErr }

	d := &Device{DevPath: "/dev/bus/usb/001/002"}
	if _, err := d.Open(); !errors.Is(err, wantErr) {
		t.Errorf("Open error = %v, want it to wrap %v", err, wantErr)
	}
}

func TestMirrorTypeValues(t *testing.T) {
	if int(DirectionOut) != int(usbfs.DirectionOut) {
		t.Errorf("DirectionOut = %d, want %d", DirectionOut, usbfs.DirectionOut)
	}
	if int(DirectionIn) != int(usbfs.DirectionIn) {
		t.Errorf("DirectionIn = %d, want %d", DirectionIn, usbfs.DirectionIn)
	}
	speeds := []struct {
		pub Speed
		raw usbfs.USBFSSpeed
	}{
		{SpeedUnknown, usbfs.USBFSSpeedUnknown},
		{SpeedLow, usbfs.USBFSSpeedLow},
		{SpeedFull, usbfs.USBFSSpeedFull},
		{SpeedHigh, usbfs.USBFSSpeedHigh},
		{SpeedWireless, usbfs.USBFSSpeedWireless},
		{SpeedSuper, usbfs.USBFSSpeedSuper},
		{SpeedSuperPlus, usbfs.USBFSSpeedSuperPlus},
	}
	for _, s := range speeds {
		if int(s.pub) != int(s.raw) {
			t.Errorf("mirror Speed %d != usbfs speed %d", s.pub, s.raw)
		}
	}
}
