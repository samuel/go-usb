package usb

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"samuelks.com/usb/internal/iokit"
)

// fakeDevice is an in-memory ioDevice. Completions are delivered on a new
// goroutine, as IOKit delivers them on the run-loop thread, never from inside
// the submitting call.
type fakeDevice struct {
	// endpoints lists each interface's endpoint addresses by interface number.
	// Only these interfaces can be opened.
	endpoints map[int][]uint8
	// shared makes Opened report false, as for a device another client holds.
	shared bool
	// dropAborts makes aborts complete nothing, as if the completions were
	// lost, so teardown must force-complete the transfers.
	dropAborts bool
	// controlFn services a control transfer, returning its IOReturn and
	// length. When nil, control transfers stay pending until aborted.
	controlFn func(requestType, request byte, value, index uint16, data []byte) (uint32, int)

	speed   uint8
	address uint16
	owners  map[int]string
	// hubPorts is HubPorts' answer; nil means the device is not a hub.
	hubPorts []uint8
	// keepOwners marks the interfaces whose drivers a capture leaves bound,
	// as macOS does for mass storage.
	keepOwners map[int]bool
	// releasedOwners are the drivers a capture detached, restored on release.
	releasedOwners map[int]string
	entryID        uint64

	mu sync.Mutex
	// calls records the operations that change device or interface state, in
	// order, e.g. "abort 0 0x81", "close iface 0", "close".
	calls      []string
	config     uint8
	ifaces     map[int]*fakeInterface // opened interfaces
	ensured    map[ioInterface]bool
	pendingCtl []*fakePending
	closed     bool
}

// fakePending is a submitted transfer awaiting completion.
type fakePending struct {
	endpoint uint8
	streamID uint32
	isStream bool
	buf      []byte
	done     func(result uint32, n int)
	isoDone  func(result uint32, packets []iokit.IsoResult)
	isoLens  []int
	frame    uint64
}

// deliver completes p on a new goroutine.
func (p *fakePending) deliver(result uint32, n int) {
	if p.isoDone != nil {
		packets := make([]iokit.IsoResult, len(p.isoLens))
		for i, l := range p.isoLens {
			packets[i] = iokit.IsoResult{Status: result, ActualLength: min(l, n)}
		}
		go p.isoDone(result, packets)
		return
	}
	go p.done(result, n)
}

func newFakeDevice() *fakeDevice {
	return &fakeDevice{
		endpoints: map[int][]uint8{0: {0x81, 0x02}, 1: {0x83}},
		speed:     2,
		address:   7,
		owners:    map[int]string{},
		config:    1,
		entryID:   1,
		ifaces:    map[int]*fakeInterface{},
		ensured:   map[ioInterface]bool{},
	}
}

func (f *fakeDevice) record(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
}

// callLog returns a copy of the recorded calls.
func (f *fakeDevice) callLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// iface returns the opened interface num, or nil.
func (f *fakeDevice) iface(num int) *fakeInterface {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ifaces[num]
}

func (f *fakeDevice) Opened() bool { return !f.shared }

func (f *fakeDevice) Close() error {
	f.record("close")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

func (f *fakeDevice) OpenInterface(number int) (ioInterface, error) {
	eps, ok := f.endpoints[number]
	if !ok {
		return nil, iokit.ReturnError(iokit.ReturnNoDevice)
	}
	f.record("open iface %d", number)
	in := &fakeInterface{dev: f, num: number, eps: eps}
	f.mu.Lock()
	f.ifaces[number] = in
	f.mu.Unlock()
	return in, nil
}

func (f *fakeDevice) EnsureInterfaceAsync(in ioInterface) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensured[in] = true
	return nil
}

func (f *fakeDevice) SubmitControl(requestType, request byte, value, index uint16, data []byte, _ uint32, done func(result uint32, n int)) (iokit.CompletionID, error) {
	p := &fakePending{buf: data, done: done}
	if f.controlFn != nil {
		result, n := f.controlFn(requestType, request, value, index, data)
		p.deliver(result, n)
		return 0, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pendingCtl = append(f.pendingCtl, p)
	return 0, nil
}

func (f *fakeDevice) AbortControl() error {
	f.record("abort control")
	f.mu.Lock()
	ps := f.pendingCtl
	f.pendingCtl = nil
	f.mu.Unlock()
	if !f.dropAborts {
		for _, p := range ps {
			p.deliver(iokit.ReturnAborted, 0)
		}
	}
	return nil
}

func (f *fakeDevice) GetConfiguration() (uint8, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.config, nil
}

func (f *fakeDevice) SetConfiguration(cfg uint8) error {
	f.record("set config %d", cfg)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.config = cfg
	return nil
}

func (f *fakeDevice) Reset() error {
	f.record("reset")
	return nil
}

func (f *fakeDevice) EntryID() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.entryID
}

// ReEnumerate models a capture or release as observed on hardware. A capture
// keeps the device object but ends this process's hold on its interfaces and
// detaches the interface drivers, except those in keepOwners. A release
// replaces the device object, under a new entry ID, and restores the drivers.
func (f *fakeDevice) ReEnumerate(options uint32) error {
	switch options {
	case iokit.ReEnumerateCapture:
		f.record("reenumerate capture")
	case iokit.ReEnumerateRelease:
		f.record("reenumerate release")
	default:
		f.record("reenumerate %#x", options)
	}
	f.mu.Lock()
	ifaces := slices.Collect(maps.Values(f.ifaces))
	f.ifaces = map[int]*fakeInterface{}
	switch options {
	case iokit.ReEnumerateCapture:
		f.releasedOwners, f.owners = f.owners, map[int]string{}
		for n, o := range f.releasedOwners {
			if f.keepOwners[n] {
				f.owners[n] = o
			}
		}
	case iokit.ReEnumerateRelease:
		f.owners, f.releasedOwners = f.releasedOwners, nil
		f.entryID++
	}
	f.mu.Unlock()
	for _, in := range ifaces {
		in.mu.Lock()
		in.closed = true
		in.pending = nil
		in.mu.Unlock()
	}
	return nil
}

func (f *fakeDevice) HubPorts() ([]uint8, error) {
	if f.hubPorts == nil {
		return nil, errors.New("not a hub")
	}
	return f.hubPorts, nil
}

func (f *fakeDevice) Speed() (uint8, error)    { return f.speed, nil }
func (f *fakeDevice) Address() (uint16, error) { return f.address, nil }

func (f *fakeDevice) InterfaceOwner(ifaceNum int) (string, error) {
	if _, ok := f.endpoints[ifaceNum]; !ok {
		return "", fmt.Errorf("no interface %d", ifaceNum)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.owners[ifaceNum], nil
}

// fakeInterface is an in-memory ioInterface.
type fakeInterface struct {
	dev *fakeDevice
	num int
	eps []uint8

	// streamsMax is SupportsStreams' answer; createErr fails CreateStreams
	// with a nonzero count on the given endpoint.
	streamsMax uint32
	createErr  map[uint8]error

	mu      sync.Mutex
	closed  bool
	alt     int
	pending []*fakePending
	streams map[uint8]uint32
}

// errInterfaceClosed is what the fake returns for a call on a closed
// interface; the handle must never make one.
var errInterfaceClosed = iokit.ReturnError(0xe00002cd) // kIOReturnNotOpen

func (in *fakeInterface) Number() int { return in.num }

func (in *fakeInterface) Close() error {
	in.dev.record("close iface %d", in.num)
	in.mu.Lock()
	defer in.mu.Unlock()
	in.closed = true
	// Whatever is still pending never completes; teardown force-completes it.
	in.pending = nil
	return nil
}

func (in *fakeInterface) HasEndpoint(endpoint uint8) bool { return slices.Contains(in.eps, endpoint) }

func (in *fakeInterface) checkOpen() error {
	if in.closed {
		return errInterfaceClosed
	}
	return nil
}

func (in *fakeInterface) ClearHalt(endpoint uint8) error {
	in.dev.record("clear halt %d %#x", in.num, endpoint)
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.checkOpen()
}

func (in *fakeInterface) ResetEndpoint(endpoint uint8) error {
	in.dev.record("reset endpoint %d %#x", in.num, endpoint)
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.checkOpen()
}

func (in *fakeInterface) SetAlternate(alt int) error {
	in.dev.record("set alt %d %d", in.num, alt)
	in.mu.Lock()
	defer in.mu.Unlock()
	in.alt = alt
	return in.checkOpen()
}

func (in *fakeInterface) submit(p *fakePending) (iokit.CompletionID, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if err := in.checkOpen(); err != nil {
		return 0, err
	}
	in.pending = append(in.pending, p)
	return 0, nil
}

func (in *fakeInterface) SubmitRead(endpoint uint8, buf []byte, done func(result uint32, n int)) (iokit.CompletionID, error) {
	return in.submit(&fakePending{endpoint: endpoint, buf: buf, done: done})
}

func (in *fakeInterface) SubmitWrite(endpoint uint8, buf []byte, done func(result uint32, n int)) (iokit.CompletionID, error) {
	return in.submit(&fakePending{endpoint: endpoint, buf: buf, done: done})
}

// take removes and returns the pending transfers match selects.
func (in *fakeInterface) take(match func(*fakePending) bool) []*fakePending {
	in.mu.Lock()
	defer in.mu.Unlock()
	var taken, kept []*fakePending
	for _, p := range in.pending {
		if match(p) {
			taken = append(taken, p)
		} else {
			kept = append(kept, p)
		}
	}
	in.pending = kept
	return taken
}

func (in *fakeInterface) abortWhere(match func(*fakePending) bool) error {
	in.mu.Lock()
	err := in.checkOpen()
	in.mu.Unlock()
	if err != nil {
		return err
	}
	for _, p := range in.take(match) {
		if !in.dev.dropAborts {
			p.deliver(iokit.ReturnAborted, 0)
		}
	}
	return nil
}

func (in *fakeInterface) AbortPipe(endpoint uint8) error {
	in.dev.record("abort %d %#x", in.num, endpoint)
	return in.abortWhere(func(p *fakePending) bool { return p.endpoint == endpoint })
}

// complete delivers the oldest pending transfer on endpoint with data,
// copied into its buffer for an IN endpoint. It reports whether one was
// pending.
func (in *fakeInterface) complete(endpoint uint8, data []byte) bool {
	var first *fakePending
	in.take(func(p *fakePending) bool {
		if first == nil && p.endpoint == endpoint {
			first = p
			return true
		}
		return false
	})
	if first == nil {
		return false
	}
	n := len(first.buf)
	if endpoint&0x80 != 0 {
		n = copy(first.buf, data)
	}
	first.deliver(iokit.ReturnSuccess, n)
	return true
}

// numPending returns how many transfers are pending.
func (in *fakeInterface) numPending() int {
	in.mu.Lock()
	defer in.mu.Unlock()
	return len(in.pending)
}

func (in *fakeInterface) BusFrameNumber() (uint64, error) { return 1000, nil }

func (in *fakeInterface) SubmitIsoch(endpoint uint8, buf []byte, frameStart uint64, reqLengths []int, done func(result uint32, packets []iokit.IsoResult)) (iokit.CompletionID, error) {
	return in.submit(&fakePending{endpoint: endpoint, buf: buf, isoDone: done, isoLens: slices.Clone(reqLengths), frame: frameStart})
}

func (in *fakeInterface) SupportsStreams(uint8) (uint32, error) { return in.streamsMax, nil }

func (in *fakeInterface) CreateStreams(endpoint uint8, n uint32) error {
	in.dev.record("create streams %#x %d", endpoint, n)
	if err := in.createErr[endpoint]; err != nil && n != 0 {
		return err
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.streams == nil {
		in.streams = map[uint8]uint32{}
	}
	in.streams[endpoint] = n
	return nil
}

func (in *fakeInterface) ConfiguredStreams(endpoint uint8) (uint32, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.streams[endpoint], nil
}

func (in *fakeInterface) SubmitStreamRead(endpoint uint8, streamID uint32, buf []byte, done func(result uint32, n int)) (iokit.CompletionID, error) {
	return in.submit(&fakePending{endpoint: endpoint, streamID: streamID, isStream: true, buf: buf, done: done})
}

func (in *fakeInterface) SubmitStreamWrite(endpoint uint8, streamID uint32, buf []byte, done func(result uint32, n int)) (iokit.CompletionID, error) {
	return in.submit(&fakePending{endpoint: endpoint, streamID: streamID, isStream: true, buf: buf, done: done})
}

func (in *fakeInterface) AbortStreams(endpoint uint8, streamID uint32) error {
	in.dev.record("abort stream %d %#x %d", in.num, endpoint, streamID)
	return in.abortWhere(func(p *fakePending) bool {
		return p.isStream && p.endpoint == endpoint && p.streamID == streamID
	})
}

var _ ioDevice = (*fakeDevice)(nil)

// openFake opens a handle on f through the openDevice seam, closing it when
// the test ends.
func openFake(t *testing.T, f *fakeDevice, opts ...OpenOption) *DeviceHandle {
	t.Helper()
	orig := openDevice
	openDevice = func(uint32) (ioDevice, error) { return f, nil }
	t.Cleanup(func() { openDevice = orig })
	h, err := (&Device{DevPath: "iokit://1"}).Open(opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() }) //nolint:errcheck // idempotent; tests check Close themselves
	return h
}

// fakeCapture lets the process capture devices, or not, and makes a
// re-enumeration return at once, recording each wait, for the test.
func fakeCapture(t *testing.T, allowed bool) *[]uint64 {
	t.Helper()
	origAllowed, origAwait, origTimeout := captureAllowed, awaitReEnumerated, reEnumerateTimeout
	var waited []uint64
	captureAllowed = func() bool { return allowed }
	awaitReEnumerated = func(_ uint32, oldID uint64, _ time.Duration) error {
		waited = append(waited, oldID)
		return nil
	}
	reEnumerateTimeout = 50 * time.Millisecond
	t.Cleanup(func() {
		captureAllowed, awaitReEnumerated, reEnumerateTimeout = origAllowed, origAwait, origTimeout
	})
	return &waited
}

// shortDrain shortens drainTimeout for the test.
func shortDrain(t *testing.T) {
	t.Helper()
	orig := drainTimeout
	drainTimeout = 20 * time.Millisecond
	t.Cleanup(func() { drainTimeout = orig })
}

// waitPending waits until in has n pending transfers, so a test can act on a
// transfer a blocked call submitted from another goroutine.
func waitPending(t *testing.T, in *fakeInterface, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for in.numPending() != n {
		if time.Now().After(deadline) {
			t.Fatalf("interface %d: %d transfers pending, want %d", in.num, in.numPending(), n)
		}
		time.Sleep(time.Millisecond)
	}
}

// requireDone fails the test unless tr has completed with status want.
func requireDone(t *testing.T, tr interface {
	Done() <-chan struct{}
	Status() TransferStatus
}, want TransferStatus) {
	t.Helper()
	select {
	case <-tr.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("transfer did not complete")
	}
	if got := tr.Status(); got != want {
		t.Errorf("status = %v, want %v", got, want)
	}
}
