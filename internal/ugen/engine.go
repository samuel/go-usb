//go:build freebsd

package ugen

import (
	"errors"
	"fmt"
	"log/slog"
	"math/bits"
	"slices"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
	"samuelks.com/usb/internal/usberr"
)

// Transfer is one transfer to submit. The caller fills in the exported fields
// and does not change them, or touch the buffers, until Complete is called.
type Transfer struct {
	// Endpoint is the endpoint address, 0 for a control transfer.
	Endpoint uint8
	// Stream is the bulk stream ID, 0 for none.
	Stream uint16
	// Buffers holds the data of each frame: a control transfer's setup packet
	// and then its data, if any; one packet each of an isochronous transfer;
	// and a bulk or interrupt transfer's one buffer.
	Buffers [][]byte
	// Isochronous marks a transfer on an isochronous endpoint.
	Isochronous bool
	// Complete is called once, when the transfer ends. It runs on the engine's
	// goroutine, or on that of the call that ended the transfer, and must not
	// call the Device.
	Complete func(Result)

	eng *engine

	// eng.mu guards the fields below.
	slot      *slot // while the kernel has the transfer
	pos       int   // bytes finished of a transfer split into pieces
	cancelled bool
}

// maxPiece is the most data given to the kernel at once for a bulk or interrupt
// endpoint. The kernel accepts up to 32 MiB, but its xHCI driver was seen to never
// finish a transfer that takes more than one 64 KiB descriptor under QEMU, even
// for umass. libusb does not go over this size either.
const maxPiece = 64 << 10

// split reports whether t is larger than one piece. Its pieces run one after
// another, each started when the last one filled up, so that a short packet ends
// the transfer without another piece taking the data that follows it.
func (t *Transfer) split() bool {
	return !t.Isochronous && t.Endpoint != 0 && len(t.Buffers[0]) > maxPiece
}

func (t *Transfer) key() slotKey {
	return slotKey{endpoint: t.Endpoint, stream: t.Stream, iso: t.Isochronous}
}

// frames returns the buffers to hand to the kernel next.
func (t *Transfer) frames() [][]byte {
	if !t.split() {
		return t.Buffers
	}
	b := t.Buffers[0][t.pos:]
	return [][]byte{b[:min(len(b), maxPiece)]}
}

// Result is the outcome of a transfer.
type Result struct {
	// Status is a Status* constant or another usb_error_t value.
	Status int
	// NoDevice reports that the transfer failed because the device is gone.
	NoDevice bool
	// Lengths holds the bytes transferred in each frame. If the transfer did not
	// succeed it is nil, since the kernel then reports no data or lengths, except
	// for the pieces of a large transfer that did.
	Lengths []int
	// Err is set instead of Status when the kernel refused the transfer after
	// Submit had accepted it.
	Err error
}

// slotKey identifies the endpoint and stream a slot is open on.
type slotKey struct {
	endpoint uint8
	stream   uint16
	iso      bool
}

// slot is one entry of the kernel's endpoint table. A slot stays open on its
// endpoint after a transfer, so the next one skips the allocation that
// USB_FS_OPEN does.
type slot struct {
	index    uint8
	key      slotKey
	maxBytes int // capacity; for isochronous, of each frame
	maxFrame int // capacity in frames
	// buffers and lengths are the per-frame arrays the table entry points to.
	buffers []uintptr
	lengths []uint32
	t       *Transfer // in flight, or nil
	used    uint64    // engine.clock at the last submit
}

// engine runs transfers over one descriptor's USB_FS slot table. A poller
// goroutine waits for the descriptor to become readable, which signals a
// completed slot, and reaps it.
type engine struct {
	fd           int
	connected    func() bool // reports whether the device is attached
	park         func()      // runs a control transfer on the kernel's own slot
	wakeR, wakeW int         // a pipe that wakes the poller
	pollerDone   chan struct{}

	// mu guards the fields below and the table. It is held across USB_FS_START,
	// USB_FS_STOP, and USB_FS_COMPLETE, so a slot never changes under them.
	mu    sync.Mutex
	table []fsEndpoint
	slots [maxSlots]*slot
	// queued holds transfers waiting for a split transfer ahead of them on the
	// same endpoint, whose pieces they must not come between.
	queued map[slotKey][]*Transfer
	// orphans holds transfers the kernel cancelled by itself. It does so shortly
	// before it reports the device gone, so they wait to learn whether it is.
	orphans     []completion
	orphanUntil time.Time
	clock       uint64
	dead        bool // the descriptor no longer works; no submit can succeed
	closed      bool // stop was called
}

// errDestroyed is returned for a submit on a descriptor that no longer works.
var errDestroyed = errors.New("usb: device was reconfigured by another process")

func newEngine(path string, connected func() bool, park func()) (*engine, error) {
	fd, err := openNode(path, unix.O_RDWR)
	if err != nil {
		return nil, err
	}
	e := &engine{
		fd:         fd,
		connected:  connected,
		park:       park,
		pollerDone: make(chan struct{}),
		table:      make([]fsEndpoint, maxSlots),
		queued:     map[slotKey][]*Transfer{},
	}
	in := fsInit{Endpoints: uintptr(unsafe.Pointer(&e.table[0])), EPIndexMax: maxSlots}
	if err := ioctl(fd, reqFSInit, unsafe.Pointer(&in)); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("usb: start transfer engine: %w", err)
	}
	var p [2]int
	if err := unix.Pipe2(p[:], unix.O_CLOEXEC|unix.O_NONBLOCK); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("usb: pipe: %w", err)
	}
	e.wakeR, e.wakeW = p[0], p[1]
	go e.poller()
	return e, nil
}

// ioctl issues one of the requests that do not take the enumeration lock. It
// returns ENXIO once the descriptor no longer works: the kernel does, until the
// device node itself is gone and devfs answers with ENOTTY.
func (e *engine) ioctl(req uintptr, arg unsafe.Pointer) error {
	err := sysIoctl(e.fd, req, arg)
	if err == unix.ENOTTY {
		return unix.ENXIO
	}
	return err
}

// submit starts t, or queues it behind a split transfer.
func (e *engine) submit(t *Transfer) error {
	if len(t.Buffers) == 0 {
		return errors.New("usb: transfer has no buffers")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.dead {
		return errDestroyed
	}
	t.eng = e
	if e.blocked(t.key()) {
		e.queued[t.key()] = append(e.queued[t.key()], t)
		return nil
	}
	return e.start(t)
}

// blocked reports whether a new transfer must wait its turn. The caller holds
// e.mu.
func (e *engine) blocked(key slotKey) bool {
	if len(e.queued[key]) != 0 {
		return true
	}
	for _, s := range e.slots {
		if s != nil && s.key == key && s.t != nil && s.t.split() {
			return true
		}
	}
	return false
}

// start gives t to the kernel on a slot open on its endpoint. The caller holds
// e.mu.
func (e *engine) start(t *Transfer) error {
	s, err := e.slotFor(t)
	if err != nil {
		return err
	}
	return e.startOn(s, t)
}

// startOn gives t, or its next piece, to the kernel on an idle slot. The caller
// holds e.mu.
func (e *engine) startOn(s *slot, t *Transfer) error {
	frames := t.frames()
	for i, b := range frames {
		s.buffers[i] = 0
		if len(b) != 0 {
			s.buffers[i] = uintptr(unsafe.Pointer(&b[0]))
		}
		s.lengths[i] = uint32(len(b))
	}
	// Short frames are always allowed: with them forbidden, the kernel reports
	// neither the data nor its length.
	e.table[s.index] = fsEndpoint{
		Buffers:   uintptr(unsafe.Pointer(&s.buffers[0])),
		Lengths:   uintptr(unsafe.Pointer(&s.lengths[0])),
		NumFrames: uint32(len(frames)),
		Flags:     fsFlagSingleShortOK | fsFlagMultiShortOK,
	}
	// t, and through it the buffers, stays referenced by the slot until it is
	// reaped.
	e.clock++
	s.t, s.used = t, e.clock
	t.slot = s
	if err := e.ioctl(reqFSStart, unsafe.Pointer(&s.index)); err != nil {
		e.release(s)
		if err == unix.ENXIO && e.connected() {
			return errDestroyed
		}
		return Errno(err)
	}
	return nil
}

// startQueued starts the transfers waiting on an endpoint, up to and including
// the next split one. It returns those that failed to start. The caller holds
// e.mu.
func (e *engine) startQueued(key slotKey) []completion {
	var failed []completion
	for len(e.queued[key]) != 0 {
		t := e.queued[key][0]
		if e.queued[key] = e.queued[key][1:]; len(e.queued[key]) == 0 {
			delete(e.queued, key)
		}
		if err := e.start(t); err != nil {
			failed = append(failed, completion{t, Result{Err: err, NoDevice: errors.Is(err, usberr.ErrNoDevice)}})
			continue
		}
		if t.split() {
			break
		}
	}
	return failed
}

// release detaches a slot from its finished transfer. The kernel can report a
// stopped slot complete more than once, so the addresses are cleared to give
// a repeat nothing to copy. The caller holds e.mu.
func (e *engine) release(s *slot) {
	s.t.slot = nil
	s.t = nil
	clear(s.buffers)
	clear(s.lengths)
}

// slotFor returns an idle slot open on t's endpoint that is large enough for t.
// The caller holds e.mu.
func (e *engine) slotFor(t *Transfer) (*slot, error) {
	key, frames := t.key(), t.frames()
	var size int
	for _, b := range frames {
		if t.Isochronous {
			size = max(size, len(b))
		} else {
			size += len(b)
		}
	}
	free := -1
	var lru, small *slot
	for i, s := range e.slots {
		switch {
		case s == nil:
			if free < 0 {
				free = i
			}
		case s.t != nil:
		case s.key == key && s.maxFrame >= len(frames) && (s.maxBytes >= size || s.key.iso):
			if s.maxBytes < size {
				return nil, fmt.Errorf("usb: isochronous packet length %d exceeds endpoint %#x's maximum of %d", size, t.Endpoint, s.maxBytes)
			}
			return s, nil
		case s.key == key:
			small = s
		case lru == nil || s.used < lru.used:
			lru = s
		}
	}
	// Replace an idle slot of this endpoint that is too small rather than keep
	// both, then prefer an unused slot to closing another endpoint's.
	switch {
	case small != nil:
		free = int(small.index)
		e.closeSlot(small)
	case free < 0 && lru != nil:
		free = int(lru.index)
		e.closeSlot(lru)
	case free < 0:
		return nil, fmt.Errorf("usb: %d transfers are already in flight: %w", maxSlots, usberr.ErrBusy)
	}
	s, err := e.openSlot(uint8(free), key, size, len(frames))
	if errors.Is(err, unix.ENOMEM) {
		// The kernel limits the transfers set up on one endpoint, idle or not.
		idle, busy := e.closeIdle()
		if idle {
			s, err = e.openSlot(uint8(free), key, size, len(frames))
		}
		if errors.Is(err, unix.ENOMEM) && busy {
			err = fmt.Errorf("%w: %w", usberr.ErrBusy, err)
		}
	}
	if err != nil {
		return nil, err
	}
	if s.key.iso && size > s.maxBytes {
		return nil, fmt.Errorf("usb: isochronous packet length %d exceeds endpoint %#x's maximum of %d", size, t.Endpoint, s.maxBytes)
	}
	return s, nil
}

// minSlotSize is the smallest buffer a slot is opened with, so that transfers
// of a few different small sizes share one.
const minSlotSize = 4096

// openSlot opens slot index on an endpoint with room for size bytes, rounded up
// so transfers of similar sizes share it. The caller holds e.mu.
func (e *engine) openSlot(index uint8, key slotKey, size, frames int) (*slot, error) {
	req := fsOpenStream{
		fsOpen: fsOpen{
			MaxFrames: uint32(frames),
			EPIndex:   index,
			EPNo:      key.endpoint,
		},
		StreamID: key.stream,
	}
	switch {
	case key.iso:
		// MaxBufSize 0 makes the kernel size every frame for the endpoint's
		// largest packet.
	case key.endpoint == 0:
		req.MaxFrames = 2 // setup and data
		fallthrough
	default:
		req.MaxBufSize = 1 << bits.Len(uint(max(size, minSlotSize)-1))
	}
	var err error
	if key.stream != 0 {
		err = ioctl(e.fd, reqFSOpenStream, unsafe.Pointer(&req))
	} else {
		err = ioctl(e.fd, reqFSOpen, unsafe.Pointer(&req.fsOpen))
	}
	if errors.Is(err, unix.ENXIO) && e.connected() {
		return nil, errDestroyed
	}
	if err != nil {
		return nil, fmt.Errorf("usb: open endpoint %#x: %w", key.endpoint, err)
	}
	s := &slot{
		index:    index,
		key:      key,
		maxBytes: int(req.MaxBufSize),
		maxFrame: int(req.MaxFrames),
	}
	if key.iso {
		s.maxBytes = int(req.MaxPacketLength) // the largest frame
	}
	s.buffers = make([]uintptr, s.maxFrame)
	s.lengths = make([]uint32, s.maxFrame)
	e.slots[index] = s
	return s, nil
}

// parkControl moves the controller off the memory of the control slots, which
// closing them frees. QEMU's xHCI leaves its position in the last transfer it ran,
// and if that memory is reused it ignores the next control transfer, from any
// process, until that is cancelled. The kernel never frees its own slot. The
// caller holds e.mu.
func (e *engine) parkControl() {
	var used bool
	for _, s := range e.slots {
		if s == nil || s.key.endpoint != 0 {
			continue
		}
		if s.t != nil {
			return // cancelling a transfer resets the endpoint
		}
		used = true
	}
	if used && !e.dead {
		e.park()
	}
}

// closeSlot closes a slot. The kernel ends whatever it was doing first. The
// caller holds e.mu.
func (e *engine) closeSlot(s *slot) {
	if s.key.endpoint == 0 {
		e.parkControl()
	}
	if err := ioctl(e.fd, reqFSClose, unsafe.Pointer(&s.index)); err != nil && !errors.Is(err, usberr.ErrNoDevice) {
		slog.Debug("usb: failed to close endpoint slot", "endpoint", s.key.endpoint, "err", err)
	}
	e.slots[s.index] = nil
}

// closeIdle closes every idle slot. It reports whether there were any, and
// whether any busy ones remain. The caller holds e.mu.
func (e *engine) closeIdle() (idle, busy bool) {
	for _, s := range e.slots {
		switch {
		case s == nil:
		case s.t == nil:
			e.closeSlot(s)
			idle = true
		default:
			busy = true
		}
	}
	return idle, busy
}

// cancel implements Device.Cancel. The poller completes a transfer the kernel
// has, and cancel itself one still waiting in the queue.
func (e *engine) cancel(t *Transfer) error {
	e.mu.Lock()
	if t.slot != nil && !e.closed && !e.dead {
		defer e.mu.Unlock()
		t.cancelled = true
		err := e.ioctl(reqFSStop, unsafe.Pointer(&t.slot.index))
		if err == unix.ENXIO {
			return nil // the poller sees it too and fails the transfer
		}
		return Errno(err)
	}
	var done []completion
	key := t.key()
	if i := slices.Index(e.queued[key], t); i >= 0 {
		done = append(done, completion{t, Result{Status: StatusCancelled}})
		if e.queued[key] = slices.Delete(e.queued[key], i, i+1); len(e.queued[key]) == 0 {
			delete(e.queued, key)
		}
	}
	e.mu.Unlock()
	deliver(done) // none if t has completed, or is about to
	return nil
}

// completion is a finished transfer whose Complete is yet to be called, which
// must happen without e.mu.
type completion struct {
	t *Transfer
	r Result
}

func deliver(cs []completion) {
	for _, c := range cs {
		c.t.Complete(c.r)
	}
}

// reap collects the transfers the kernel has finished. The caller holds e.mu.
func (e *engine) reap() []completion {
	var done []completion
	for !e.dead {
		var index uint8
		switch err := e.ioctl(reqFSComplete, unsafe.Pointer(&index)); err {
		case nil:
		case unix.EINVAL, unix.EINTR: // EINVAL: a leftover event of a closed slot
			continue
		case unix.EBUSY: // nothing more, or a leftover event of a restarted slot
			return done
		case unix.ENXIO: // the device is gone, or the kernel destroyed the fd
			e.dead = true
			return append(done, e.failAll(!e.connected())...)
		default:
			slog.Warn("usb: failed to reap a transfer", "err", err)
			return done
		}
		if int(index) >= len(e.slots) || e.slots[index] == nil || e.slots[index].t == nil {
			continue // a repeated event of a finished slot
		}
		done = append(done, e.finish(e.slots[index])...)
	}
	return done
}

// finish handles a completed slot: it starts the next piece of a split transfer,
// or ends the transfer and starts those waiting for it. The caller holds e.mu.
func (e *engine) finish(s *slot) []completion {
	t := s.t
	entry := e.table[s.index]
	r := Result{Status: int(entry.Status)}
	if r.Status == StatusCompleted {
		r.Lengths = make([]int, len(t.Buffers))
		for i := range min(len(t.Buffers), int(entry.ActualFrames)) {
			r.Lengths[i] = int(s.lengths[i])
		}
	}
	split := t.split()
	if split {
		asked := len(t.frames()[0])
		var got int
		if r.Status == StatusCompleted {
			got = r.Lengths[0]
		}
		t.pos += got
		r.Lengths = []int{t.pos}
		if r.Status == StatusCompleted && got == asked && t.pos < len(t.Buffers[0]) {
			if t.cancelled { // the cancel came between two pieces
				r.Status = StatusCancelled
			} else if err := e.startOn(s, t); err != nil { // releases the slot
				r.Err, r.NoDevice = err, errors.Is(err, usberr.ErrNoDevice)
			} else {
				return nil
			}
		}
	}
	if s.t != nil {
		e.release(s)
	}
	if r.Status == StatusCancelled && !t.cancelled {
		e.orphans = append(e.orphans, completion{t, r})
		e.orphanUntil = time.Now().Add(orphanTimeout)
		return nil
	}
	done := []completion{{t, r}}
	if split {
		done = append(done, e.startQueued(s.key)...)
	}
	return done
}

// orphanTimeout bounds how long a transfer the kernel cancelled by itself waits
// for the kernel to report the device gone. orphanPoll is how often to check.
var (
	orphanTimeout = 2 * time.Second
	orphanPoll    = 10 * time.Millisecond
)

// takeOrphans returns the transfers in e.orphans once it is known why they were
// cancelled. The caller holds e.mu.
func (e *engine) takeOrphans() []completion {
	if len(e.orphans) == 0 {
		return nil
	}
	gone := !e.connected()
	if !gone && time.Now().Before(e.orphanUntil) {
		return nil
	}
	done := e.orphans
	e.orphans = nil
	for i := range done {
		done[i].r.NoDevice = gone
	}
	return done
}

// failAll finishes every transfer as cancelled. The kernel touches their buffers
// only in USB_FS_COMPLETE, so they can be handed back at once. The caller holds
// e.mu.
func (e *engine) failAll(noDevice bool) []completion {
	done := e.orphans
	e.orphans = nil
	for _, s := range e.slots {
		if s != nil && s.t != nil {
			done = append(done, completion{s.t, cancelledResult(s.t)})
			e.release(s)
		}
	}
	for _, ts := range e.queued {
		for _, t := range ts {
			done = append(done, completion{t, cancelledResult(t)})
		}
	}
	clear(e.queued)
	for i := range done {
		done[i].r.NoDevice = noDevice
	}
	return done
}

// cancelledResult is the result of a transfer ended early.
func cancelledResult(t *Transfer) Result {
	r := Result{Status: StatusCancelled}
	if t.pos != 0 {
		r.Lengths = []int{t.pos}
	}
	return r
}

// poller reaps completed transfers until the engine stops or its descriptor
// dies.
func (e *engine) poller() {
	defer close(e.pollerDone)
	fds := []unix.PollFd{
		// POLLOUT would start the descriptor's write FIFO.
		{Fd: int32(e.fd), Events: unix.POLLIN},
		{Fd: int32(e.wakeR), Events: unix.POLLIN},
	}
	timeout := -1
	for {
		if _, err := unix.Poll(fds, timeout); err != nil {
			if err == unix.EINTR || err == unix.EAGAIN {
				continue
			}
			slog.Error("usb: poll failed; ending transfers", "err", err)
			e.mu.Lock()
			e.dead = true
			done := e.failAll(false)
			e.mu.Unlock()
			deliver(done)
			return
		}
		e.mu.Lock()
		if e.closed {
			e.mu.Unlock()
			return
		}
		if fds[1].Revents != 0 {
			var buf [16]byte
			_, _ = unix.Read(e.wakeR, buf[:]) // only the wakeup matters
		}
		var done []completion
		if fds[0].Revents != 0 {
			done = e.reap()
		}
		done = append(done, e.takeOrphans()...)
		timeout = -1
		if len(e.orphans) != 0 {
			timeout = int(orphanPoll.Milliseconds())
		}
		dead := e.dead
		e.mu.Unlock()
		deliver(done)
		if dead {
			return
		}
	}
}

// wake makes the poller look at the engine's state.
func (e *engine) wake() {
	_, _ = unix.Write(e.wakeW, []byte{0}) // fails only when a wakeup is pending
}

// stopEndpoints closes the slots of the given endpoints and finishes their
// transfers.
func (e *engine) stopEndpoints(endpoints []uint8) {
	match := func(key slotKey) bool { return slices.Contains(endpoints, key.endpoint) }
	e.mu.Lock()
	done := e.reap() // keep the results of transfers that did finish
	for _, s := range e.slots {
		if s == nil || !match(s.key) {
			continue
		}
		e.closeSlot(s)
		if s.t != nil {
			done = append(done, completion{s.t, cancelledResult(s.t)})
			e.release(s)
		}
	}
	for key, ts := range e.queued {
		if !match(key) {
			continue
		}
		for _, t := range ts {
			done = append(done, completion{t, cancelledResult(t)})
		}
		delete(e.queued, key)
	}
	e.orphans = slices.DeleteFunc(e.orphans, func(c completion) bool {
		if !match(c.t.key()) {
			return false
		}
		done = append(done, c)
		return true
	})
	if len(e.orphans) != 0 {
		e.wake() // the poller may not know of them
	}
	e.mu.Unlock()
	deliver(done)
}

// stop closes the descriptor, which ends every transfer, and finishes them.
func (e *engine) stop() {
	e.mu.Lock()
	e.closed = true
	done := e.reap() // keep the results of transfers that did finish
	e.mu.Unlock()
	deliver(done)

	e.wake()
	<-e.pollerDone

	e.mu.Lock()
	e.parkControl()
	// The kernel ends all I/O on the descriptor before close returns. It fails
	// with ENXIO when the device is gone, having closed the descriptor.
	_ = unix.Close(e.fd)
	e.fd = -1
	e.dead = true
	done = e.failAll(false)
	e.mu.Unlock()
	deliver(done)
	_ = unix.Close(e.wakeR)
	_ = unix.Close(e.wakeW)
}
