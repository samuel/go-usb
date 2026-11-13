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
	subscribers []chan HotplugEvent
	closed      bool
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
	for _, ch := range subs {
		close(ch)
	}
	return err
}

// HotplugEvents returns a channel that receives device arrival and removal
// events. The first call starts background monitoring, which on Linux requires
// CAP_NET_ADMIN and otherwise returns ErrHotplugUnsupported.
//
// Only events occurring after the call are delivered; devices already present
// are not replayed. Delivery is best-effort: events are dropped if a subscriber
// does not keep up, so re-enumerate when certainty is needed. Context.Close
// closes the channel.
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
	c.subscribers = append(c.subscribers, ch)
	return ch, nil
}

// onHotplug runs on the reader goroutine and fans an event out to subscribers
// without blocking.
func (c *Context) onHotplug(ev HotplugEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, ch := range c.subscribers {
		select {
		case ch <- ev:
		default: // subscriber is full; drop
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
	// TODO: cache devices in the context and avoid some refetches when possible?
	return enumerateDevices(ctx)
}
