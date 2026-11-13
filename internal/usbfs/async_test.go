//go:build linux

package usbfs

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// fakeKernel models the usbfs async URB queue behind the ioctl seam. The device
// fd is the write end of a pipe: draining the pipe makes it writable, which is
// how the real fd reports EPOLLOUT when a completion is ready to reap, and
// filling it clears that. Closing the read end raises EPOLLERR, as a disconnect
// does.
type fakeKernel struct {
	t    *testing.T
	r, w int

	mu        sync.Mutex
	pending   []*URB // submitted, not yet completed
	completed []*URB // ready to reap
	gone      bool   // disconnected
	reapErrs  []error
	calls     []string
	ignoreDel bool // DISCARDURB leaves the URB pending, as a kill still in progress
}

func newFakeKernel(t *testing.T) (*fakeKernel, *DeviceDesc) {
	t.Helper()
	var p [2]int
	if err := unix.Pipe2(p[:], unix.O_NONBLOCK|unix.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	k := &fakeKernel{t: t, r: p[0], w: p[1]}
	t.Cleanup(func() {
		if k.r >= 0 {
			_ = unix.Close(k.r)
		}
	})
	k.fill()
	orig := sysIoctl
	t.Cleanup(func() { sysIoctl = orig })
	sysIoctl = k.ioctl
	return k, &DeviceDesc{fd: k.w, epfd: -1, evfd: -1, inflight: map[*URB]struct{}{}}
}

// fill makes the device fd not writable, so the poller sees no completion.
func (k *fakeKernel) fill() {
	buf := make([]byte, 4096)
	for {
		if _, err := unix.Write(k.w, buf); err != nil {
			return
		}
	}
}

// drain makes the device fd writable, so the poller wakes to reap.
func (k *fakeKernel) drain() {
	buf := make([]byte, 65536)
	for {
		if n, err := unix.Read(k.r, buf); err != nil || n == 0 {
			return
		}
	}
}

// signal sets the fd's readiness to match the completed queue. Callers hold mu.
func (k *fakeKernel) signal() {
	if k.gone {
		return // the read end is closed; EPOLLERR stays raised
	}
	if len(k.completed) != 0 {
		k.drain()
	} else {
		k.fill()
	}
}

func (k *fakeKernel) ioctl(_ int, req IoctlRequest, data unsafe.Pointer) (int, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	switch req {
	case USBDEVFS_SUBMITURB:
		k.calls = append(k.calls, "submit")
		if k.gone {
			return 0, unix.ENODEV
		}
		k.pending = append(k.pending, (*URB)(data))
	case USBDEVFS_DISCARDURB:
		k.calls = append(k.calls, "discard")
		u := (*URB)(data)
		i := slices.Index(k.pending, u)
		if i < 0 {
			return 0, unix.EINVAL
		}
		if !k.ignoreDel {
			k.pending = slices.Delete(k.pending, i, i+1)
			u.Status = -int32(unix.ECONNRESET)
			k.completed = append(k.completed, u)
			k.signal()
		}
	case USBDEVFS_REAPURBNDELAY:
		k.calls = append(k.calls, "reap")
		if len(k.reapErrs) != 0 {
			err := k.reapErrs[0]
			k.reapErrs = k.reapErrs[1:]
			return 0, err
		}
		if len(k.completed) == 0 {
			if k.gone {
				return 0, unix.ENODEV
			}
			return 0, unix.EAGAIN
		}
		*(**URB)(data) = k.completed[0]
		k.completed = k.completed[1:]
		k.signal()
	default:
		k.t.Errorf("unexpected ioctl %#x", uint32(req))
		return 0, unix.ENOTTY
	}
	return 0, nil
}

// complete finishes a pending URB with the given status.
func (k *fakeKernel) complete(u *URB, status int32) {
	k.mu.Lock()
	defer k.mu.Unlock()
	i := slices.Index(k.pending, u)
	if i < 0 {
		k.t.Fatalf("complete: URB %p is not pending", u)
	}
	k.pending = slices.Delete(k.pending, i, i+1)
	u.Status = status
	k.completed = append(k.completed, u)
	k.signal()
}

// disconnect kills every pending URB, as the kernel does on unplug, and raises
// EPOLLERR on the device fd.
func (k *fakeKernel) disconnect() {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, u := range k.pending {
		u.Status = -int32(unix.ESHUTDOWN)
	}
	k.completed = append(k.completed, k.pending...)
	k.pending = nil
	k.gone = true
	_ = unix.Close(k.r)
	k.r = -1
}

// callsSince returns the ioctls issued after the first n.
func (k *fakeKernel) callsSince(n int) []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.calls[n:])
}

func (k *fakeKernel) numCalls() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.calls)
}

// completions records every URB the engine hands back.
type completions struct {
	mu  sync.Mutex
	got map[*URB][]int32
	ch  chan struct{}
	// onDone, if set, runs inside the callback.
	onDone func(*URB)
}

func newCompletions() *completions {
	return &completions{got: map[*URB][]int32{}, ch: make(chan struct{}, 64)}
}

func (c *completions) cb(u *URB) {
	if c.onDone != nil {
		c.onDone(u)
	}
	c.mu.Lock()
	c.got[u] = append(c.got[u], u.Status)
	c.mu.Unlock()
	c.ch <- struct{}{}
}

func (c *completions) wait(t *testing.T, n int) {
	t.Helper()
	for range n {
		select {
		case <-c.ch:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for a completion")
		}
	}
}

func (c *completions) statuses(u *URB) []int32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.got[u])
}

// A reap error other than ENODEV is not a disconnect: the in-flight URB must
// still complete normally, exactly once, instead of being failed while the
// kernel owns it.
func TestPollerReapErrorIsNotDisconnect(t *testing.T) {
	k, d := newFakeKernel(t)
	c := newCompletions()
	if err := d.StartAsync(c.cb); err != nil {
		t.Fatal(err)
	}
	u := &URB{}
	if err := d.SubmitURB(u); err != nil {
		t.Fatal(err)
	}
	k.mu.Lock()
	k.reapErrs = []error{unix.EFAULT}
	k.mu.Unlock()
	k.complete(u, 0)
	c.wait(t, 1)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if got := c.statuses(u); !slices.Equal(got, []int32{0}) {
		t.Errorf("completions = %v, want exactly one with status 0", got)
	}
}

// After a disconnect the poller drains the kernel's queue and fails the rest.
// From then on the kernel owns no URB, so neither the poller nor Close may
// discard or reap again: a reap could hand back memory already recycled.
func TestPollerNoReapAfterDisconnect(t *testing.T) {
	k, d := newFakeKernel(t)
	c := newCompletions()
	if err := d.StartAsync(c.cb); err != nil {
		t.Fatal(err)
	}
	u1, u2 := &URB{}, &URB{}
	for _, u := range []*URB{u1, u2} {
		if err := d.SubmitURB(u); err != nil {
			t.Fatal(err)
		}
	}
	k.disconnect()
	c.wait(t, 2)

	// Let the poller finish handling the disconnect before marking.
	deadline := time.Now().Add(5 * time.Second)
	for {
		d.amu.Lock()
		done := d.disconnected
		d.amu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("poller never recorded the disconnect")
		}
		time.Sleep(time.Millisecond)
	}
	mark := k.numCalls()

	if err := d.SubmitURB(&URB{}); !errors.Is(err, unix.ENODEV) {
		t.Errorf("SubmitURB after disconnect = %v, want ENODEV", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if calls := k.callsSince(mark); len(calls) != 0 {
		t.Errorf("ioctls after the disconnect was handled = %v, want none", calls)
	}
	for _, u := range []*URB{u1, u2} {
		if got := c.statuses(u); !slices.Equal(got, []int32{-int32(unix.ESHUTDOWN)}) {
			t.Errorf("completions = %v, want exactly one with status -ESHUTDOWN", got)
		}
	}
}

// Close must fail a URB the kernel has not returned only after closing the
// device fd, since until the fd is released the kernel may still write into the
// URB and its buffer.
func TestCloseFailsStragglersAfterFdClosed(t *testing.T) {
	k, d := newFakeKernel(t)
	k.ignoreDel = true
	c := newCompletions()
	fd := d.fd
	var fdOpen bool
	c.onDone = func(*URB) {
		_, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		fdOpen = !errors.Is(err, unix.EBADF)
	}
	if err := d.StartAsync(c.cb); err != nil {
		t.Fatal(err)
	}
	u := &URB{}
	if err := d.SubmitURB(u); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	c.wait(t, 1)
	if fdOpen {
		t.Error("the straggler was failed while the device fd was still open")
	}
	if got := c.statuses(u); !slices.Equal(got, []int32{-int32(unix.ECONNRESET)}) {
		t.Errorf("completions = %v, want exactly one with status -ECONNRESET", got)
	}
	if !slices.Contains(k.callsSince(0), "discard") {
		t.Error("Close did not ask the kernel to discard the in-flight URB")
	}
}

// A discarded URB the kernel returns before the fd is closed is reaped
// normally and not failed a second time.
func TestCloseReapsDiscardedURB(t *testing.T) {
	_, d := newFakeKernel(t)
	c := newCompletions()
	if err := d.StartAsync(c.cb); err != nil {
		t.Fatal(err)
	}
	u := &URB{}
	if err := d.SubmitURB(u); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	c.wait(t, 1)
	if got := c.statuses(u); !slices.Equal(got, []int32{-int32(unix.ECONNRESET)}) {
		t.Errorf("completions = %v, want exactly one with status -ECONNRESET", got)
	}
}
