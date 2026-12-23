//go:build freebsd

package ugen

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// Sources of the kernel's device events. devd reads devctlPath, which allows
// one reader, and rebroadcasts each event on devdPath. Tests replace them.
var (
	devdPath   = "/var/run/devd.seqpacket.pipe"
	devctlPath = "/dev/devctl"
)

// hotplugRetry is how often a lost connection to devd is retried. Tests
// shorten it.
var hotplugRetry = time.Second

// maxEventSize exceeds the kernel's longest event, DEVCTL_BUFFER bytes.
const maxEventSize = 8192

// HotplugReader delivers kernel device events from devd, or from the kernel
// itself where devd is not running.
type HotplugReader struct {
	onEvent func(map[string]string)
	onLost  func()

	fd           int // -1 while disconnected
	wakeR, wakeW int
	done         chan struct{}
	stopOnce     sync.Once
}

// NewHotplugReader connects to devd, or failing that opens /dev/devctl, which
// needs root, and starts reading. It calls onEvent with the variables of each
// USB notification, and onLost when events may have been missed: once when devd
// goes away and again when the connection to it is restored.
func NewHotplugReader(onEvent func(map[string]string), onLost func()) (*HotplugReader, error) {
	fd, err := openEvents()
	if err != nil {
		return nil, err
	}
	var p [2]int
	if err := unix.Pipe2(p[:], unix.O_CLOEXEC|unix.O_NONBLOCK); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("usb: pipe: %w", err)
	}
	r := &HotplugReader{
		onEvent: onEvent,
		onLost:  onLost,
		fd:      fd,
		wakeR:   p[0],
		wakeW:   p[1],
		done:    make(chan struct{}),
	}
	go r.reader()
	return r, nil
}

// openEvents opens the event source.
func openEvents() (int, error) {
	fd, devdErr := dialDevd()
	if devdErr == nil {
		return fd, nil
	}
	fd, err := unix.Open(devctlPath, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, errors.Join(
			fmt.Errorf("usb: connect to devd: %w", devdErr),
			fmt.Errorf("usb: open %s: %w", devctlPath, err),
		)
	}
	// The kernel queues events while nobody reads them, starting at boot.
	// Those describe the past.
	buf := make([]byte, maxEventSize)
	for readable(fd) {
		if _, err := unix.Read(fd, buf); err != nil && err != unix.EINTR {
			break
		}
	}
	return fd, nil
}

func dialDevd() (int, error) {
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	if err := unix.Connect(fd, &unix.SockaddrUnix{Name: devdPath}); err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

// readable reports whether a read of fd would not block. /dev/devctl ignores
// O_NONBLOCK.
func readable(fd int) bool {
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	n, err := unix.Poll(fds, 0)
	return err == nil && n > 0
}

func (r *HotplugReader) reader() {
	defer close(r.done)
	buf := make([]byte, maxEventSize)
	for {
		// poll ignores a negative descriptor, which leaves the timeout.
		timeout := -1
		if r.fd < 0 {
			timeout = int(hotplugRetry.Milliseconds())
		}
		fds := []unix.PollFd{
			{Fd: int32(r.wakeR), Events: unix.POLLIN},
			{Fd: int32(r.fd), Events: unix.POLLIN},
		}
		if _, err := unix.Poll(fds, timeout); err != nil {
			if err == unix.EINTR || err == unix.EAGAIN {
				continue
			}
			slog.Error("usb: poll failed; hotplug monitoring stopped", "err", err)
			r.onLost()
			return
		}
		if fds[0].Revents != 0 {
			return // Stop was called
		}
		if r.fd < 0 {
			if fd, err := openEvents(); err == nil {
				r.fd = fd
				r.onLost()
			}
			continue
		}
		if fds[1].Revents == 0 {
			continue
		}
		n, err := unix.Read(r.fd, buf)
		if err == unix.EINTR {
			continue
		}
		if err != nil || n == 0 {
			// devd exited, or dropped this client for falling behind.
			slog.Debug("usb: lost the device event source", "err", err)
			_ = unix.Close(r.fd)
			r.fd = -1
			r.onLost()
			continue
		}
		if vars, ok := parseEvent(string(buf[:n])); ok {
			r.onEvent(vars)
		}
	}
}

// Stop ends the reader and waits for it to exit.
func (r *HotplugReader) Stop() error {
	r.stopOnce.Do(func() {
		// The pipe is empty, so the write cannot fail or block.
		_, _ = unix.Write(r.wakeW, []byte{0})
		<-r.done
		if r.fd >= 0 {
			_ = unix.Close(r.fd)
		}
		_ = unix.Close(r.wakeR)
		_ = unix.Close(r.wakeW)
	})
	return nil
}

// parseEvent parses a USB notification, a line of the form
//
//	!system=USB subsystem=DEVICE type=ATTACH ugen=ugen0.2 sernum="a \"b\"" ...
//
// into its variables. It reports false for any other event.
func parseEvent(s string) (map[string]string, bool) {
	s, ok := strings.CutPrefix(s, "!")
	if !ok {
		return nil, false
	}
	vars := map[string]string{}
	for {
		s = strings.TrimLeft(s, " \n\x00")
		key, rest, ok := strings.Cut(s, "=")
		if !ok {
			break
		}
		var value string
		if quoted, ok := strings.CutPrefix(rest, `"`); ok {
			value, s = unquote(quoted)
		} else {
			end := strings.IndexAny(rest, " \n\x00")
			if end < 0 {
				end = len(rest)
			}
			value, s = rest[:end], rest[end:]
		}
		vars[key] = value
	}
	return vars, vars["system"] == "USB"
}

// unquote reads a string up to its closing quote, undoing the backslash escapes
// of the kernel's devctl_safe_quote_sb, and returns it with what follows.
func unquote(s string) (value, rest string) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '"':
			return b.String(), s[i+1:]
		case s[i] == '\\' && i+1 < len(s):
			i++
			b.WriteByte(s[i])
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String(), ""
}
