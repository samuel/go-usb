package usb

import (
	"context"
	"errors"
	"sync"
)

// hotplugChannelBuffer is the per-subscriber buffer size.
const hotplugChannelBuffer = 16

// Context is the entry point to the library. It owns hotplug monitoring and
// must be closed when no longer needed. It is safe for concurrent use.
type Context struct {
	mu          sync.Mutex
	reader      hotplugReader
	subscribers []*hotplugSub
	closed      bool
}

// hotplugSub is one HotplugEvents channel. lost records that an event was
// dropped and HotplugEventsLost is still owed. Context.mu guards it.
type hotplugSub struct {
	ch   chan HotplugEvent
	lost bool
}

// NewContext returns a new Context.
func NewContext() *Context {
	return &Context{}
}

// Close stops hotplug monitoring (if started) and closes all subscriber channels.
func (c *Context) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	reader := c.reader
	subs := c.subscribers
	c.subscribers = nil
	// Stop joins the reader goroutine, which calls onHotplug and takes mu.
	c.mu.Unlock()

	var err error
	if reader != nil {
		err = reader.Stop()
	}
	for _, s := range subs {
		close(s.ch)
	}
	return err
}

// HotplugEvents returns a channel that receives device arrival and removal
// events. The first call starts background monitoring. It needs no special
// privileges, except on FreeBSD without devd; it returns ErrHotplugUnsupported
// where the platform refuses it.
//
// Only events occurring after the call are delivered; devices already present
// are not replayed. When events are lost, because the subscriber did not keep up
// the kernel's netlink buffer overflowed (Linux), or the connection to devd was
// lost and again when it is restored (FreeBSD), the channel receives a
// HotplugEventsLost event once there is room; re-enumerate then to resync.
// Context.Close closes the channel.
//
// On Linux an arrival is reported when the kernel adds the device, which can
// be before udev has created its /dev/bus/usb node or set the node's
// permissions, so an immediate Open may fail with ErrNoDevice or ErrAccess.
// Retry the Open briefly in that case.
//
// On FreeBSD the events come from devd. Where devd is not running they are read
// from /dev/devctl, which needs root and allows one reader, so devd cannot start
// until Context.Close.
func (c *Context) HotplugEvents() (<-chan HotplugEvent, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, errors.New("usb: context is closed")
	}
	if c.reader == nil {
		r, err := newHotplugReader(c.onHotplug)
		if err != nil {
			return nil, err
		}
		c.reader = r
	}
	ch := make(chan HotplugEvent, hotplugChannelBuffer)
	c.subscribers = append(c.subscribers, &hotplugSub{ch: ch})
	return ch, nil
}

// onHotplug runs on the reader goroutine and fans an event out to subscribers
// without blocking. A full subscriber drops the event and is owed a
// HotplugEventsLost, delivered ahead of its next event once it has room. A
// HotplugEventsLost from the reader marks every subscriber the same way.
func (c *Context) onHotplug(ev HotplugEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range c.subscribers {
		if ev.Type == HotplugEventsLost {
			s.lost = true
		}
		if s.lost {
			select {
			case s.ch <- HotplugEvent{Type: HotplugEventsLost}:
				s.lost = false
			default:
				continue // still full; ev is lost too
			}
			if ev.Type == HotplugEventsLost {
				continue
			}
		}
		select {
		case s.ch <- ev:
		default:
			s.lost = true
		}
	}
}

// ErrDeviceNotFound is returned by OpenDeviceWithVIDPID when no connected device
// matches the requested vendor and product ID.
var ErrDeviceNotFound = errors.New("usb: device not found")

// OpenDeviceWithVIDPID enumerates connected devices, opens the first one whose
// vendor and product IDs match, and returns its handle. It returns
// ErrDeviceNotFound if no device matches.
func (c *Context) OpenDeviceWithVIDPID(ctx context.Context, vid, pid uint16) (*DeviceHandle, error) {
	devs, err := c.EnumerateDevices(ctx)
	if err != nil {
		return nil, err
	}
	dev := findByVIDPID(devs, vid, pid)
	if dev == nil {
		return nil, ErrDeviceNotFound
	}
	return dev.Open()
}

// findByVIDPID returns the first device in the tree matching vid and pid.
func findByVIDPID(devs []*Device, vid, pid uint16) *Device {
	for _, d := range devs {
		if d.VendorID == vid && d.ProductID == pid {
			return d
		}
		if match := findByVIDPID(d.Children, vid, pid); match != nil {
			return match
		}
	}
	return nil
}

// EnumerateDevices returns the devices currently present on the system as a
// tree of root devices, each with its children.
func (c *Context) EnumerateDevices(ctx context.Context) ([]*Device, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return enumerateDevices(ctx)
}
