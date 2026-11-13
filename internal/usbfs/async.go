//go:build linux

package usbfs

import (
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// SubmitURB queues a URB for asynchronous transfer. The URB and the buffer it
// references must stay alive and unmodified until the completion callback fires.
func (d *DeviceDesc) SubmitURB(u *URB) error {
	d.amu.Lock()
	if d.closing {
		d.amu.Unlock()
		return unix.ENODEV
	}
	d.inflight[u] = struct{}{}
	d.amu.Unlock()

	if _, err := ioctl(d.fd, USBDEVFS_SUBMITURB, unsafe.Pointer(u)); err != nil {
		d.amu.Lock()
		delete(d.inflight, u)
		d.amu.Unlock()
		return fmt.Errorf("usb: failed to submit URB: %w", err)
	}
	runtime.KeepAlive(u)
	return nil
}

// DiscardURB asks the kernel to cancel an in-flight URB. It delivers no
// completion of its own: the URB still completes through the reap path, with
// status -ECONNRESET. EINVAL, ENOENT and ENODEV mean the URB already completed or
// the device is gone, and are reported as success.
func (d *DeviceDesc) DiscardURB(u *URB) error {
	_, err := ioctl(d.fd, USBDEVFS_DISCARDURB, unsafe.Pointer(u))
	runtime.KeepAlive(u)
	switch {
	case err == nil,
		errors.Is(err, unix.EINVAL),
		errors.Is(err, unix.ENOENT),
		errors.Is(err, unix.ENODEV):
		return nil
	default:
		return fmt.Errorf("usb: failed to discard URB: %w", err)
	}
}

// reapOne reaps a single completed URB, returning (nil, nil) when none is ready.
func (d *DeviceDesc) reapOne() (*URB, error) {
	var u *URB
	if _, err := ioctl(d.fd, USBDEVFS_REAPURBNDELAY, unsafe.Pointer(&u)); err != nil {
		if errors.Is(err, unix.EAGAIN) {
			return nil, nil
		}
		return nil, err
	}
	return u, nil
}

// StartAsync lazily starts the per-device event loop, an epoll instance watching
// the device fd for reapable completions and disconnects plus an eventfd to stop
// the poller. onComplete is invoked for every reaped URB, on the poller goroutine.
//
// Only the first call starts the loop; every later call returns the first call's
// outcome. A failed start must keep reporting its error, since submitting a URB
// with no poller to reap it would hang the transfer forever.
func (d *DeviceDesc) StartAsync(onComplete func(*URB)) error {
	d.asyncOnce.Do(func() {
		epfd, err := unix.EpollCreate1(unix.EPOLL_CLOEXEC)
		if err != nil {
			d.asyncStartErr = fmt.Errorf("usb: epoll_create1: %w", err)
			return
		}
		evfd, err := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
		if err != nil {
			_ = unix.Close(epfd)
			d.asyncStartErr = fmt.Errorf("usb: eventfd: %w", err)
			return
		}
		// EPOLLHUP and EPOLLERR are reported regardless of the interest mask, so
		// only EPOLLOUT, set when a URB is ready to reap, is needed.
		if err := unix.EpollCtl(epfd, unix.EPOLL_CTL_ADD, d.fd, &unix.EpollEvent{Events: unix.EPOLLOUT, Fd: int32(d.fd)}); err != nil {
			_ = unix.Close(epfd)
			_ = unix.Close(evfd)
			d.asyncStartErr = fmt.Errorf("usb: epoll_ctl add device: %w", err)
			return
		}
		if err := unix.EpollCtl(epfd, unix.EPOLL_CTL_ADD, evfd, &unix.EpollEvent{Events: unix.EPOLLIN, Fd: int32(evfd)}); err != nil {
			_ = unix.Close(epfd)
			_ = unix.Close(evfd)
			d.asyncStartErr = fmt.Errorf("usb: epoll_ctl add eventfd: %w", err)
			return
		}

		d.amu.Lock()
		d.epfd = epfd
		d.evfd = evfd
		d.completion = onComplete
		d.pollerDone = make(chan struct{})
		d.amu.Unlock()
		go d.poller()
	})
	return d.asyncStartErr
}

// stopAsync wakes the poller, waits for it to drain in-flight transfers and exit,
// then closes the epoll and eventfd. It does nothing if the loop never started.
func (d *DeviceDesc) stopAsync() {
	d.amu.Lock()
	d.closing = true
	evfd := d.evfd
	done := d.pollerDone
	d.amu.Unlock()
	if done == nil {
		return // async never started
	}

	var buf [8]byte
	binary.NativeEndian.PutUint64(buf[:], 1)
	_, _ = unix.Write(evfd, buf[:])
	<-done

	d.amu.Lock()
	if d.epfd >= 0 {
		_ = unix.Close(d.epfd)
		d.epfd = -1
	}
	if d.evfd >= 0 {
		_ = unix.Close(d.evfd)
		d.evfd = -1
	}
	d.amu.Unlock()
}

// poller reaps completions on EPOLLOUT, fails in-flight transfers on disconnect,
// and exits when stopAsync writes the eventfd.
func (d *DeviceDesc) poller() {
	defer close(d.pollerDone)
	events := make([]unix.EpollEvent, 8)
	deviceWatched := true
	for {
		n, err := unix.EpollWait(d.epfd, events, -1)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return
		}
		var wake, deviceReady, deviceErr bool
		for _, ev := range events[:n] {
			switch int(ev.Fd) {
			case d.evfd:
				wake = true
			case d.fd:
				if ev.Events&(unix.EPOLLHUP|unix.EPOLLERR) != 0 {
					deviceErr = true
				}
				if ev.Events&unix.EPOLLOUT != 0 {
					deviceReady = true
				}
			}
		}
		if deviceReady || deviceErr {
			if err := d.reapAll(); err != nil {
				deviceErr = true // a failed reap, such as ENODEV, means disconnect
			}
		}
		if deviceErr && deviceWatched {
			// Stop watching a dead fd, which EPOLLHUP would busy-loop on, and
			// fail anything the kernel could not return.
			_ = unix.EpollCtl(d.epfd, unix.EPOLL_CTL_DEL, d.fd, nil)
			deviceWatched = false
			d.failInflight(-int32(unix.ENODEV))
		}
		if wake {
			d.drainOnClose()
			return
		}
	}
}

// reapAll reaps and dispatches every ready URB until EAGAIN.
func (d *DeviceDesc) reapAll() error {
	for {
		u, err := d.reapOne()
		if err != nil {
			return err
		}
		if u == nil {
			return nil
		}
		d.dispatch(u)
	}
}

// dispatch removes a URB from the in-flight set and delivers it to the completion
// callback, which is invoked without holding the lock.
func (d *DeviceDesc) dispatch(u *URB) {
	d.amu.Lock()
	delete(d.inflight, u)
	cb := d.completion
	d.amu.Unlock()
	if cb != nil {
		cb(u)
	}
}

// failInflight completes every remaining in-flight URB with the given status, for
// when the kernel cannot return them, such as a disconnect or close.
func (d *DeviceDesc) failInflight(status int32) {
	d.amu.Lock()
	urbs := make([]*URB, 0, len(d.inflight))
	for u := range d.inflight {
		urbs = append(urbs, u)
	}
	clear(d.inflight)
	cb := d.completion
	d.amu.Unlock()
	for _, u := range urbs {
		u.Status = status
		if cb != nil {
			cb(u)
		}
	}
}

// drainOnClose cancels and reaps every in-flight URB, then completes any the
// kernel could not return, so no caller's Wait blocks forever.
func (d *DeviceDesc) drainOnClose() {
	d.amu.Lock()
	urbs := make([]*URB, 0, len(d.inflight))
	for u := range d.inflight {
		urbs = append(urbs, u)
	}
	d.amu.Unlock()
	for _, u := range urbs {
		_, _ = ioctl(d.fd, USBDEVFS_DISCARDURB, unsafe.Pointer(u))
		runtime.KeepAlive(u)
	}
	_ = d.reapAll()
	d.failInflight(-int32(unix.ECONNRESET))
}
