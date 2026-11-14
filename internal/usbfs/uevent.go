//go:build linux

package usbfs

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"

	"golang.org/x/sys/unix"
)

// parseUevent parses a netlink uevent datagram, an "ACTION@DEVPATH" header
// followed by NUL-separated "KEY=VALUE" entries, into its properties.
func parseUevent(buf []byte) map[string]string {
	m := make(map[string]string)
	for tok := range bytes.SplitSeq(buf, []byte{0}) {
		if len(tok) == 0 {
			continue
		}
		before, after, ok := bytes.Cut(tok, []byte{'='})
		if !ok {
			continue // the ACTION@DEVPATH header
		}
		m[string(before)] = string(after)
	}
	return m
}

// UeventReader receives kernel uevents from a netlink socket and delivers each
// parsed message to onMessage on its own goroutine.
type UeventReader struct {
	fd, epfd, evfd int
	readerDone     chan struct{}
	onMessage      func(map[string]string)
	onOverflow     func()
	stopOnce       sync.Once
}

// NewUeventReader opens and binds the netlink uevent socket and starts reading.
// It calls onMessage with each kernel uevent, and onOverflow when the socket's
// receive buffer overflowed and uevents were lost. The kernel lets any process
// join the uevent group, so binding fails, with unix.EPERM, only where a
// sandbox forbids it.
func NewUeventReader(onMessage func(map[string]string), onOverflow func()) (*UeventReader, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_KOBJECT_UEVENT)
	if err != nil {
		return nil, fmt.Errorf("usb: netlink socket: %w", err)
	}
	// Uevents are dropped on receive-buffer overflow, so ask for a large buffer.
	// SO_RCVBUFFORCE bypasses the rmem_max cap but needs CAP_NET_ADMIN; without
	// it, fall back to SO_RCVBUF, which rmem_max caps.
	if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUFFORCE, 1<<21); err != nil {
		_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUF, 1<<21)
	}
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: 1}); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("usb: bind netlink uevent group: %w", err)
	}

	epfd, err := unix.EpollCreate1(unix.EPOLL_CLOEXEC)
	if err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("usb: epoll_create1: %w", err)
	}
	evfd, err := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
	if err != nil {
		_ = unix.Close(epfd)
		_ = unix.Close(fd)
		return nil, fmt.Errorf("usb: eventfd: %w", err)
	}
	for _, add := range []struct {
		fd  int
		ev  uint32
		who string
	}{{fd, unix.EPOLLIN, "netlink"}, {evfd, unix.EPOLLIN, "eventfd"}} {
		if err := unix.EpollCtl(epfd, unix.EPOLL_CTL_ADD, add.fd, &unix.EpollEvent{Events: add.ev, Fd: int32(add.fd)}); err != nil {
			_ = unix.Close(evfd)
			_ = unix.Close(epfd)
			_ = unix.Close(fd)
			return nil, fmt.Errorf("usb: epoll_ctl add %s: %w", add.who, err)
		}
	}

	r := &UeventReader{
		fd:         fd,
		epfd:       epfd,
		evfd:       evfd,
		readerDone: make(chan struct{}),
		onMessage:  onMessage,
		onOverflow: onOverflow,
	}
	go r.reader()
	return r, nil
}

func (r *UeventReader) reader() {
	defer close(r.readerDone)
	events := make([]unix.EpollEvent, 4)
	buf := make([]byte, 8192)
	for {
		n, err := unix.EpollWait(r.epfd, events, -1)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return
		}
		for _, ev := range events[:n] {
			switch int(ev.Fd) {
			case r.evfd:
				return // stop requested
			case r.fd:
				cnt, from, err := unix.Recvfrom(r.fd, buf, 0)
				if err != nil {
					r.recvError(err)
					continue
				}
				// Accept only kernel multicast messages, rejecting unicast
				// datagrams a local process could forge.
				nl, ok := from.(*unix.SockaddrNetlink)
				if !ok || nl.Pid != 0 || nl.Groups == 0 {
					continue
				}
				if r.onMessage != nil {
					r.onMessage(parseUevent(buf[:cnt]))
				}
			}
		}
	}
}

// recvError handles a failed receive. ENOBUFS means the kernel dropped uevents
// because the receive buffer was full; the socket keeps working. Other errors,
// such as EINTR or EAGAIN, lose nothing.
func (r *UeventReader) recvError(err error) {
	if errors.Is(err, unix.ENOBUFS) && r.onOverflow != nil {
		r.onOverflow()
	}
}

// Stop wakes the reader, waits for it to exit, and closes the netlink socket,
// epoll instance, and eventfd.
func (r *UeventReader) Stop() error {
	var err error
	r.stopOnce.Do(func() {
		var b [8]byte
		binary.NativeEndian.PutUint64(b[:], 1)
		_, _ = unix.Write(r.evfd, b[:])
		<-r.readerDone
		_ = unix.Close(r.epfd)
		_ = unix.Close(r.evfd)
		err = unix.Close(r.fd)
	})
	return err
}
