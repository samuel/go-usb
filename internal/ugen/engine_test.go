//go:build freebsd

package ugen

import (
	"bytes"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
	"samuelks.com/usb/internal/usberr"
)

// fakeKernel models a device's USB_FS_* slot engine behind the ioctl seam. The
// engine's descriptor is the read end of a pipe holding a byte while a completed
// slot waits to be reaped, which is how the real one reports POLLIN.
type fakeKernel struct {
	t *testing.T
	d *Device

	mu        sync.Mutex
	ctl       int // the Device's own descriptor
	fd        int // the engine's current descriptor
	signalW   int
	open      map[uint8]uint8 // endpoint by open slot
	pending   []uint8         // started slots, oldest first
	completed []fakeDone
	calls     []string
	starts    [][]int // frame lengths of each start
	epLimit   int     // slots an endpoint can have open, 0 for no limit
	hang      int     // control transfers to leave pending
	requests  int     // USB_DO_REQUEST calls
	gone      bool    // unplugged
	destroyed bool    // the engine's descriptor was destroyed
}

type fakeDone struct {
	slot   uint8
	status int32
	data   []byte
}

func newFakeKernel(t *testing.T) *fakeKernel {
	t.Helper()
	k := &fakeKernel{t: t, ctl: -1, fd: -1, open: map[uint8]uint8{}}
	origOpen, origIoctl := sysOpen, sysIoctl
	t.Cleanup(func() { sysOpen, sysIoctl = origOpen, origIoctl })
	sysOpen, sysIoctl = k.openNode, k.ioctl
	d, err := Open("/dev/ugen0.2", false)
	if err != nil {
		t.Fatal(err)
	}
	k.d = d
	t.Cleanup(func() { _ = d.Close() })
	return k
}

func (k *fakeKernel) openNode(string, int) (int, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.gone {
		return -1, unix.ENOENT
	}
	var p [2]int
	if err := unix.Pipe2(p[:], unix.O_NONBLOCK|unix.O_CLOEXEC); err != nil {
		return -1, err
	}
	k.t.Cleanup(func() { _ = unix.Close(p[1]) })
	if k.ctl < 0 {
		k.ctl = p[0]
		return p[0], nil
	}
	k.fd, k.signalW, k.destroyed = p[0], p[1], false
	clear(k.open)
	k.pending, k.completed = nil, nil
	k.calls = append(k.calls, "engine")
	return p[0], nil
}

// ioctl implements the engine's requests. The engine holds its mutex across
// them, so the table and slots can be read.
func (k *fakeKernel) ioctl(fd int, req uintptr, arg unsafe.Pointer) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.gone {
		return unix.ENOTTY
	}
	if fd == k.fd && k.destroyed {
		return unix.ENXIO
	}
	switch req {
	case reqFSInit, reqIfaceDriverDetach:
		return nil
	case reqDoRequest:
		k.requests++
		return nil
	case reqFSOpen, reqFSOpenStream:
		o := (*fsOpen)(arg)
		var n int
		for _, ep := range k.open {
			if ep == o.EPNo {
				n++
			}
		}
		if k.epLimit != 0 && n >= k.epLimit {
			return unix.ENOMEM
		}
		k.open[o.EPIndex] = o.EPNo
		o.MaxPacketLength = 512
		k.calls = append(k.calls, "open")
		return nil
	}
	index := *(*uint8)(arg)
	switch req {
	case reqFSStart:
		e := k.d.eng
		n := int(e.table[index].NumFrames)
		var lengths []int
		for _, l := range e.slots[index].lengths[:n] {
			lengths = append(lengths, int(l))
		}
		k.starts = append(k.starts, lengths)
		if k.open[index] == 0 {
			if k.hang == 0 {
				k.finish(fakeDone{slot: index, data: make([]byte, lengths[n-1])})
				return nil
			}
			k.hang--
		}
		k.pending = append(k.pending, index)
	case reqFSStop:
		if index >= maxSlots {
			return unix.EINVAL
		}
		k.stop(index)
	case reqFSClose:
		delete(k.open, index)
		k.pending = slices.DeleteFunc(k.pending, func(i uint8) bool { return i == index })
		k.calls = append(k.calls, "close")
	case reqFSComplete:
		if len(k.completed) == 0 {
			var buf [16]byte
			_, _ = unix.Read(k.fd, buf[:])
			return unix.EBUSY
		}
		c := k.completed[0]
		k.completed = k.completed[1:]
		if _, ok := k.open[c.slot]; !ok {
			return unix.EINVAL
		}
		k.copyOut(c)
		*(*uint8)(arg) = c.slot
	default:
		k.t.Errorf("unexpected ioctl %#x", req)
		return unix.ENOTTY
	}
	return nil
}

// copyOut writes a completion into the slot's table entry and buffers.
func (k *fakeKernel) copyOut(c fakeDone) {
	e := k.d.eng
	entry, s := &e.table[c.slot], e.slots[c.slot]
	entry.Status = c.status
	if c.status != StatusCompleted {
		return
	}
	frames := s.t.frames()
	entry.ActualFrames = uint32(len(frames))
	if s.key.endpoint == 0 {
		frames = frames[1:] // the setup packet's length stands
	}
	for i, f := range frames {
		n := copy(f, c.data)
		c.data = c.data[n:]
		s.lengths[len(s.t.frames())-len(frames)+i] = uint32(n)
	}
}

func (k *fakeKernel) stop(index uint8) {
	if i := slices.Index(k.pending, index); i >= 0 {
		k.pending = slices.Delete(k.pending, i, i+1)
		k.finish(fakeDone{slot: index, status: StatusCancelled})
	}
}

// finish queues a completion. The caller holds k.mu.
func (k *fakeKernel) finish(c fakeDone) {
	k.completed = append(k.completed, c)
	_, _ = unix.Write(k.signalW, []byte{0})
}

// complete finishes the oldest started transfer.
func (k *fakeKernel) complete(status int32, data []byte) {
	k.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		k.mu.Lock()
		if len(k.pending) != 0 {
			index := k.pending[0]
			k.pending = k.pending[1:]
			k.finish(fakeDone{index, status, data})
			k.mu.Unlock()
			return
		}
		k.mu.Unlock()
		if time.Now().After(deadline) {
			k.t.Fatal("no transfer started")
		}
		time.Sleep(time.Millisecond)
	}
}

func (k *fakeKernel) count(call string) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	var n int
	for _, c := range k.calls {
		if c == call {
			n++
		}
	}
	return n
}

// pendingTransfer is a submitted Transfer and where its result goes.
type pendingTransfer struct {
	*Transfer
	result chan Result
}

func newTransfer(endpoint uint8, buffers ...[]byte) *pendingTransfer {
	p := &pendingTransfer{result: make(chan Result, 2)}
	p.Transfer = &Transfer{Endpoint: endpoint, Buffers: buffers, Complete: func(r Result) { p.result <- r }}
	return p
}

func (k *fakeKernel) submit(endpoint uint8, buffers ...[]byte) *pendingTransfer {
	k.t.Helper()
	p := newTransfer(endpoint, buffers...)
	if err := k.d.Submit(p.Transfer); err != nil {
		k.t.Fatalf("Submit: %v", err)
	}
	return p
}

func (p *pendingTransfer) wait(t *testing.T) Result {
	t.Helper()
	select {
	case r := <-p.result:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("transfer did not complete")
		return Result{}
	}
}

func (p *pendingTransfer) want(t *testing.T, status int, lengths ...int) {
	t.Helper()
	r := p.wait(t)
	if r.Status != status || !slices.Equal(r.Lengths, lengths) || r.NoDevice || r.Err != nil {
		t.Errorf("result = %+v, want status %d lengths %v", r, status, lengths)
	}
}

func TestTransferReusesSlot(t *testing.T) {
	k := newFakeKernel(t)
	for range 3 {
		buf := make([]byte, 64)
		p := k.submit(0x81, buf)
		k.complete(StatusCompleted, []byte("hello"))
		p.want(t, StatusCompleted, 5)
		if string(buf[:5]) != "hello" {
			t.Errorf("data = %q", buf[:5])
		}
	}
	if n := k.count("open"); n != 1 {
		t.Errorf("slots opened = %d, want 1", n)
	}
	// A larger transfer replaces the slot.
	p := k.submit(0x81, make([]byte, 5000))
	k.complete(StatusCompleted, nil)
	p.want(t, StatusCompleted, 0)
	if o, c := k.count("open"), k.count("close"); o != 2 || c != 1 {
		t.Errorf("slots opened = %d, closed = %d, want 2 and 1", o, c)
	}
}

func TestTransferStatus(t *testing.T) {
	k := newFakeKernel(t)
	p := k.submit(0x81, make([]byte, 8))
	k.complete(StatusStalled, nil)
	p.want(t, StatusStalled)
}

func TestIsochronousFrames(t *testing.T) {
	k := newFakeKernel(t)
	p := newTransfer(0x83, make([]byte, 4), make([]byte, 4), make([]byte, 4))
	p.Isochronous = true
	if err := k.d.Submit(p.Transfer); err != nil {
		t.Fatal(err)
	}
	k.complete(StatusCompleted, make([]byte, 10))
	p.want(t, StatusCompleted, 4, 4, 2)

	big := newTransfer(0x83, make([]byte, 513))
	big.Isochronous = true
	if err := k.d.Submit(big.Transfer); err == nil {
		t.Error("a packet over the endpoint's maximum was accepted")
	}
}

func TestCancel(t *testing.T) {
	k := newFakeKernel(t)
	p, other := k.submit(0x81, make([]byte, 8)), k.submit(0x81, make([]byte, 8))
	if err := k.d.Cancel(p.Transfer); err != nil {
		t.Fatal(err)
	}
	p.want(t, StatusCancelled)
	if err := k.d.Cancel(p.Transfer); err != nil {
		t.Errorf("second Cancel: %v", err)
	}
	k.complete(StatusCompleted, []byte{1})
	other.want(t, StatusCompleted, 1)
	if len(p.result) != 0 {
		t.Error("completed twice")
	}
}

func TestSplitTransfer(t *testing.T) {
	data := make([]byte, 2*maxPiece+100)
	for i := range data {
		data[i] = byte(i * 7)
	}
	k := newFakeKernel(t)
	buf := make([]byte, len(data))
	p := k.submit(0x81, buf)
	k.complete(StatusCompleted, data[:maxPiece])
	k.complete(StatusCompleted, data[maxPiece:2*maxPiece])
	k.complete(StatusCompleted, data[2*maxPiece:])
	p.want(t, StatusCompleted, len(data))
	if !bytes.Equal(buf, data) {
		t.Error("data differs")
	}
	if want := [][]int{{maxPiece}, {maxPiece}, {100}}; !slices.EqualFunc(k.starts, want, slices.Equal[[]int]) {
		t.Errorf("starts = %v, want %v", k.starts, want)
	}
}

// TestSplitTransferShort checks that a short piece ends the transfer, and that
// the transfers queued behind it start only then, in order.
func TestSplitTransferShort(t *testing.T) {
	k := newFakeKernel(t)
	p := k.submit(0x81, make([]byte, 3*maxPiece))
	second := k.submit(0x81, make([]byte, 16))
	third := k.submit(0x81, make([]byte, 2*maxPiece))
	fourth := k.submit(0x81, make([]byte, 16))
	otherEP := k.submit(0x02, make([]byte, 32))
	k.complete(StatusCompleted, make([]byte, maxPiece))
	k.complete(StatusCompleted, make([]byte, 32))
	otherEP.want(t, StatusCompleted, 32)
	k.complete(StatusCompleted, make([]byte, 10))
	p.want(t, StatusCompleted, maxPiece+10)
	k.complete(StatusCompleted, make([]byte, 3))
	second.want(t, StatusCompleted, 3)
	k.complete(StatusCompleted, nil)
	third.want(t, StatusCompleted, 0)
	k.complete(StatusCompleted, make([]byte, 4))
	fourth.want(t, StatusCompleted, 4)
}

func TestSplitTransferCancel(t *testing.T) {
	k := newFakeKernel(t)
	p, queued, last := k.submit(0x81, make([]byte, 3*maxPiece)), k.submit(0x81, make([]byte, 16)), k.submit(0x81, make([]byte, 16))
	if err := k.d.Cancel(queued.Transfer); err != nil {
		t.Fatal(err)
	}
	queued.want(t, StatusCancelled)
	k.complete(StatusCompleted, make([]byte, maxPiece))
	for {
		k.mu.Lock()
		n := len(k.starts)
		k.mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if err := k.d.Cancel(p.Transfer); err != nil {
		t.Fatal(err)
	}
	p.want(t, StatusCancelled, maxPiece)
	k.complete(StatusCompleted, []byte{1})
	last.want(t, StatusCompleted, 1)
}

func TestSlotExhaustion(t *testing.T) {
	k := newFakeKernel(t)
	k.epLimit = 3
	idle := k.submit(0x02, []byte{1})
	k.complete(StatusCompleted, []byte{1})
	idle.want(t, StatusCompleted, 1)
	var ps []*pendingTransfer
	for range 3 {
		ps = append(ps, k.submit(0x81, make([]byte, 8)))
	}
	if err := k.d.Submit(newTransfer(0x81, make([]byte, 8)).Transfer); !errors.Is(err, usberr.ErrBusy) || !errors.Is(err, unix.ENOMEM) {
		t.Errorf("fourth Submit = %v, want ErrBusy and ENOMEM", err)
	}
	k.epLimit = 0
	for len(ps) < maxSlots {
		ps = append(ps, k.submit(0x81, make([]byte, 8)))
	}
	if err := k.d.Submit(newTransfer(0x81, make([]byte, 8)).Transfer); !errors.Is(err, usberr.ErrBusy) {
		t.Errorf("Submit with every slot busy = %v, want ErrBusy", err)
	}
	k.d.StopTransfers()
	for _, p := range ps {
		p.want(t, StatusCancelled)
	}
}

func TestSlotEviction(t *testing.T) {
	k := newFakeKernel(t)
	use := func(ep uint8, stream uint16) {
		p := newTransfer(ep, make([]byte, 8))
		p.Stream = stream
		if err := k.d.Submit(p.Transfer); err != nil {
			t.Fatal(err)
		}
		k.complete(StatusCompleted, nil)
		p.want(t, StatusCompleted, 0)
	}
	for i := range uint16(maxSlots) {
		use(0x81, i+1)
	}
	use(0x81, 1) // now stream 2's slot is the oldest
	use(0x82, 0)
	use(0x81, 1)
	if n := k.count("open"); n != maxSlots+1 {
		t.Errorf("slots opened = %d, want %d", n, maxSlots+1)
	}
}

func TestStopEndpoints(t *testing.T) {
	k := newFakeKernel(t)
	p, split := k.submit(0x81, make([]byte, 8)), k.submit(0x82, make([]byte, 2*maxPiece))
	queued, kept := k.submit(0x82, make([]byte, 8)), k.submit(0x83, make([]byte, 8))
	k.d.StopEndpoints([]uint8{0x81, 0x82})
	for _, p := range []*pendingTransfer{p, split, queued} {
		if len(p.result) != 1 {
			t.Fatal("transfer still in flight after StopEndpoints")
		}
		p.want(t, StatusCancelled)
	}
	k.complete(StatusCompleted, []byte{1})
	kept.want(t, StatusCompleted, 1)
}

func TestCloseEndsTransfers(t *testing.T) {
	k := newFakeKernel(t)
	p := k.submit(0x81, make([]byte, 8))
	if err := k.d.Close(); err != nil {
		t.Fatal(err)
	}
	if len(p.result) != 1 {
		t.Fatal("transfer still in flight after Close")
	}
	p.want(t, StatusCancelled)
}

// TestUnplug follows what the kernel does: it cancels the transfers, and only
// later reports the device gone.
func TestUnplug(t *testing.T) {
	k := newFakeKernel(t)
	p := k.submit(0x81, make([]byte, 8))
	k.complete(StatusCancelled, nil)
	time.Sleep(20 * time.Millisecond)
	if len(p.result) != 0 {
		t.Fatalf("completed while the device is attached: %+v", <-p.result)
	}
	k.mu.Lock()
	k.gone = true
	k.mu.Unlock()
	if r := p.wait(t); !r.NoDevice {
		t.Errorf("result = %+v, want NoDevice", r)
	}
	if err := k.d.Submit(newTransfer(0x82, make([]byte, 8)).Transfer); !errors.Is(err, usberr.ErrNoDevice) {
		t.Errorf("Submit after an unplug = %v, want ErrNoDevice", err)
	}
}

func setOrphanTimeout(t *testing.T, d time.Duration) {
	orig := orphanTimeout
	t.Cleanup(func() { orphanTimeout = orig })
	orphanTimeout = d
}

func TestKernelCancelWhileAttached(t *testing.T) {
	setOrphanTimeout(t, 30*time.Millisecond)
	k := newFakeKernel(t)
	p := k.submit(0x81, make([]byte, 8))
	k.complete(StatusCancelled, nil)
	p.want(t, StatusCancelled)
}

// TestOrphanReapedElsewhere checks that a kernel cancellation that StopEndpoints
// reaps, rather than the poller, still completes.
func TestOrphanReapedElsewhere(t *testing.T) {
	setOrphanTimeout(t, 30*time.Millisecond)
	k := newFakeKernel(t)
	p := k.submit(0x81, make([]byte, 8))
	e := k.d.eng
	e.mu.Lock() // keep the poller out
	k.mu.Lock()
	k.pending = nil
	k.completed = []fakeDone{{slot: 0, status: StatusCancelled}}
	k.mu.Unlock()
	e.mu.Unlock()
	k.d.StopEndpoints([]uint8{0x02})
	p.want(t, StatusCancelled)
}

func TestEngineRestartsWhenDestroyed(t *testing.T) {
	for _, reuse := range []bool{false, true} {
		k := newFakeKernel(t)
		warm := k.submit(0x81, make([]byte, 8))
		k.complete(StatusCompleted, nil)
		warm.want(t, StatusCompleted, 0)
		k.mu.Lock()
		k.destroyed = true
		k.mu.Unlock()
		ep := uint8(0x82) // needs a new slot
		if reuse {
			ep = 0x81
		}
		p := k.submit(ep, make([]byte, 8))
		k.complete(StatusCompleted, []byte{1})
		p.want(t, StatusCompleted, 1)
		if n := k.count("engine"); n != 2 {
			t.Errorf("reuse %v: engines = %d, want 2", reuse, n)
		}
	}
}

func controlTransfer(k *fakeKernel) *pendingTransfer {
	setup := SetupPacket(0x80, 6, 0x0100, 0, 18)
	return k.submit(0, setup[:], make([]byte, 18))
}

func TestControlSync(t *testing.T) {
	k := newFakeKernel(t)
	k.hang = 1 // the controller ignores the first control transfer
	controlTransfer(k).want(t, StatusCompleted, 8, 18)
	controlTransfer(k).want(t, StatusCompleted, 8, 18)
	getStatus, transfer := []int{8, 2}, []int{8, 18}
	if want := [][]int{getStatus, transfer, transfer}; !slices.EqualFunc(k.starts, want, slices.Equal[[]int]) {
		t.Errorf("starts = %v, want %v", k.starts, want)
	}
	if err := k.d.DetachInterfaceDriver(0); err != nil {
		t.Fatal(err)
	}
	controlTransfer(k).want(t, StatusCompleted, 8, 18)
	if n := len(k.starts); n != 5 {
		t.Errorf("starts after a detach = %d, want 5", n)
	}
}

func TestControlPark(t *testing.T) {
	k := newFakeKernel(t)
	k.submit(0x81, make([]byte, 8))
	k.d.StopTransfers()
	if k.requests != 0 {
		t.Errorf("requests without a control transfer = %d", k.requests)
	}
	controlTransfer(k).want(t, StatusCompleted, 8, 18)
	k.d.StopTransfers()
	if k.requests != 1 {
		t.Errorf("requests after a control transfer = %d, want 1", k.requests)
	}
	controlTransfer(k).want(t, StatusCompleted, 8, 18)
	k.mu.Lock()
	k.hang = 1
	k.mu.Unlock()
	p := controlTransfer(k)
	k.d.StopTransfers()
	p.want(t, StatusCancelled)
	if k.requests != 1 {
		t.Errorf("requests with a control transfer in flight = %d, want no more", k.requests)
	}
}
