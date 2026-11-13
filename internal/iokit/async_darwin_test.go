package iokit

import "testing"

// TestRunLoopLifecycle starts, uses, and stops many run loops. stop releases the
// run-loop reference only after the loop thread has exited, so it must not touch
// a freed CFRunLoop, and sources added after start must come off cleanly. A
// notification port provides real run-loop sources without any USB device.
func TestRunLoopLifecycle(t *testing.T) {
	if err := load(); err != nil {
		t.Fatal(err)
	}
	for range 50 {
		base := ioNotificationPortCreate(kIOMainPortDefault)
		extra := ioNotificationPortCreate(kIOMainPortDefault)
		if base == 0 || extra == 0 {
			t.Fatal("IONotificationPortCreate failed")
		}
		r := &runLoop{}
		if err := r.start(ioNotificationPortGetRunLoopSource(base)); err != nil {
			t.Fatal(err)
		}
		src := ioNotificationPortGetRunLoopSource(extra)
		r.addSource(src)
		r.removeSource(src)
		r.stop()
		r.stop() // idempotent
		r.addSource(src)
		r.removeSource(src) // both are no-ops once stopped
		if r.ref != 0 {
			t.Fatal("stop did not release the run-loop reference")
		}
		ioNotificationPortDestroy(extra)
		ioNotificationPortDestroy(base)
	}
}

// TestCompletionForget checks that a forgotten completion leaves no registry
// entry and is dropped if it fires anyway.
func TestCompletionForget(t *testing.T) {
	asyncMu.Lock()
	before := len(asyncPending)
	asyncMu.Unlock()

	var fired bool
	id := registerCompletion(func(uint32, int) { fired = true })
	id.Forget()
	asyncMu.Lock()
	after := len(asyncPending)
	asyncMu.Unlock()
	if after != before {
		t.Errorf("registry size = %d after Forget, want %d", after, before)
	}
	asyncCallback(uintptr(id), 0, 0)
	if fired {
		t.Error("a forgotten completion was still delivered")
	}
}
