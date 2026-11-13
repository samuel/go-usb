package usb

import (
	"errors"
	"testing"
)

type fakeHotplugReader struct {
	onEvent func(HotplugEvent)
	stopped bool
}

func (f *fakeHotplugReader) Stop() error { f.stopped = true; return nil }

// withFakeReader installs a fake hotplug reader and returns it; the fake's
// onEvent drives synthetic HotplugEvents into the Context.
func withFakeReader(t *testing.T) *fakeHotplugReader {
	t.Helper()
	fake := &fakeHotplugReader{}
	orig := newHotplugReader
	t.Cleanup(func() { newHotplugReader = orig })
	newHotplugReader = func(onEvent func(HotplugEvent)) (hotplugReader, error) {
		fake.onEvent = onEvent
		return fake, nil
	}
	return fake
}

func arriveEvent() HotplugEvent {
	return HotplugEvent{Type: DeviceArrived, VendorID: 0x152d, ProductID: 0x1561, BusNum: 1, DevNum: 3, Path: "/dev/bus/usb/001/003"}
}

func TestHotplugDispatchAndFanout(t *testing.T) {
	fake := withFakeReader(t)
	c := NewContext()
	defer c.Close() //nolint:errcheck // test cleanup

	ch1, err := c.HotplugEvents()
	if err != nil {
		t.Fatal(err)
	}
	ch2, err := c.HotplugEvents() // second subscriber
	if err != nil {
		t.Fatal(err)
	}

	fake.onEvent(arriveEvent())

	for i, ch := range []<-chan HotplugEvent{ch1, ch2} {
		select {
		case ev := <-ch:
			if ev.Type != DeviceArrived || ev.VendorID != 0x152d {
				t.Errorf("subscriber %d got %+v", i, ev)
			}
		default:
			t.Errorf("subscriber %d received nothing", i)
		}
	}
}

func TestHotplugFullChannelDrops(t *testing.T) {
	fake := withFakeReader(t)
	c := NewContext()
	defer c.Close() //nolint:errcheck // test cleanup
	ch, err := c.HotplugEvents()
	if err != nil {
		t.Fatal(err)
	}
	// Push more than the buffer without draining; onHotplug must not block.
	for range hotplugChannelBuffer + 5 {
		fake.onEvent(arriveEvent())
	}
	if len(ch) != hotplugChannelBuffer {
		t.Errorf("channel holds %d, want %d (extras dropped)", len(ch), hotplugChannelBuffer)
	}

	// Once drained, the next event is preceded by a single HotplugEventsLost.
	for range hotplugChannelBuffer {
		<-ch
	}
	fake.onEvent(arriveEvent())
	fake.onEvent(arriveEvent())
	want := []HotplugEventType{HotplugEventsLost, DeviceArrived, DeviceArrived}
	for i, w := range want {
		if ev := <-ch; ev.Type != w {
			t.Errorf("event %d = %v, want %v", i, ev.Type, w)
		}
	}
	if len(ch) != 0 {
		t.Errorf("%d extra events queued", len(ch))
	}
}

// A HotplugEventsLost from the reader reaches every subscriber once, even
// when one is full at the time.
func TestHotplugReaderEventsLost(t *testing.T) {
	fake := withFakeReader(t)
	c := NewContext()
	defer c.Close() //nolint:errcheck // test cleanup
	idle, err := c.HotplugEvents()
	if err != nil {
		t.Fatal(err)
	}
	for range hotplugChannelBuffer {
		fake.onEvent(arriveEvent())
	}
	fresh, err := c.HotplugEvents()
	if err != nil {
		t.Fatal(err)
	}
	fake.onEvent(HotplugEvent{Type: HotplugEventsLost})
	if ev := <-fresh; ev.Type != HotplugEventsLost || len(fresh) != 0 {
		t.Errorf("fresh subscriber got %v with %d more queued, want one HotplugEventsLost", ev.Type, len(fresh))
	}
	for range hotplugChannelBuffer {
		<-idle
	}
	fake.onEvent(arriveEvent())
	if ev := <-idle; ev.Type != HotplugEventsLost {
		t.Errorf("full subscriber's next event = %v, want HotplugEventsLost", ev.Type)
	}
	if ev := <-idle; ev.Type != DeviceArrived {
		t.Errorf("then = %v, want arrived", ev.Type)
	}
}

func TestHotplugClose(t *testing.T) {
	fake := withFakeReader(t)
	c := NewContext()
	ch, err := c.HotplugEvents()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if !fake.stopped {
		t.Error("Close did not stop the reader")
	}
	if _, open := <-ch; open {
		t.Error("subscriber channel should be closed after Close")
	}
	if _, err := c.HotplugEvents(); err == nil {
		t.Error("HotplugEvents after Close should error")
	}
}

// TestHotplugSeamErrorPropagates verifies HotplugEvents surfaces whatever error
// the platform hotplug seam returns.
func TestHotplugSeamErrorPropagates(t *testing.T) {
	orig := newHotplugReader
	t.Cleanup(func() { newHotplugReader = orig })
	wantErr := errors.New("seam boom")
	newHotplugReader = func(func(HotplugEvent)) (hotplugReader, error) {
		return nil, wantErr
	}
	c := NewContext()
	if _, err := c.HotplugEvents(); !errors.Is(err, wantErr) {
		t.Errorf("err = %v, want it to wrap %v", err, wantErr)
	}
}
