package iokit

import (
	"runtime"
	"sync"

	"github.com/ebitengine/purego"
)

// CoreFoundation run-loop bindings for the async completion path.
var (
	cfRunLoopGetCurrent       func() uintptr
	cfRunLoopRunInMode        func(mode uintptr, seconds float64, returnAfterSourceHandled bool) int32
	cfRunLoopAddSource        func(rl, source, mode uintptr)
	cfRunLoopRemoveSource     func(rl, source, mode uintptr)
	cfRetain                  func(cf uintptr) uintptr
	cfRunLoopStop             func(rl uintptr)
	cfRunLoopWakeUp           func(rl uintptr)
	cfStringCreateWithCString func(alloc uintptr, cStr string, encoding uint32) uintptr

	// kCFRunLoopDefaultMode is a CFStringRef for the default run-loop mode. It is
	// built from the constant's literal value rather than dereferencing the
	// global of the same name, which would trip vet's unsafeptr check; run loops
	// match modes by string equality, so the two are equivalent.
	kCFRunLoopDefaultMode uintptr
)

// registerAsync binds the run-loop functions and builds the default-mode string.
func registerAsync(cf uintptr) error {
	purego.RegisterLibFunc(&cfRunLoopGetCurrent, cf, "CFRunLoopGetCurrent")
	purego.RegisterLibFunc(&cfRunLoopRunInMode, cf, "CFRunLoopRunInMode")
	purego.RegisterLibFunc(&cfRunLoopAddSource, cf, "CFRunLoopAddSource")
	purego.RegisterLibFunc(&cfRunLoopRemoveSource, cf, "CFRunLoopRemoveSource")
	purego.RegisterLibFunc(&cfRetain, cf, "CFRetain")
	purego.RegisterLibFunc(&cfRunLoopStop, cf, "CFRunLoopStop")
	purego.RegisterLibFunc(&cfRunLoopWakeUp, cf, "CFRunLoopWakeUp")
	purego.RegisterLibFunc(&cfStringCreateWithCString, cf, "CFStringCreateWithCString")
	kCFRunLoopDefaultMode = cfStringCreateWithCString(0, "kCFRunLoopDefaultMode", kCFStringEncodingUTF8)
	if kCFRunLoopDefaultMode == 0 {
		return errAsyncMode
	}
	return nil
}

var errAsyncMode = errAsync("iokit: failed to create run-loop mode string")

type errAsync string

func (e errAsync) Error() string { return string(e) }

// Completion dispatch. IOUSBLib delivers every completion through one C callback,
// passing back the refCon given at submit along with the IOReturn and the bytes
// transferred. The refCon is an integer id into the registry below, never a Go
// pointer.
var (
	asyncCallbackOnce sync.Once
	asyncCallbackPtr  uintptr

	asyncMu      sync.Mutex
	asyncPending = map[CompletionID]func(result uint32, n int){}
	asyncNextID  CompletionID
)

// CompletionID identifies a registered completion: the refCon IOUSBLib passes
// back to the callback.
type CompletionID uint64

// Forget removes a completion that will never be delivered, such as one for a
// transfer force-completed on close, so its entry does not leak. A completion
// that fires anyway after Forget is dropped.
func (id CompletionID) Forget() { unregisterCompletion(id) }

// asyncCallback is the C-callable completion, run on the run-loop thread. The
// IOReturn is carried as a uint32 to avoid signed-constant overflow when
// classifying it.
func asyncCallback(refcon, result, arg0 uintptr) uintptr {
	id := CompletionID(refcon)
	asyncMu.Lock()
	fn := asyncPending[id]
	delete(asyncPending, id)
	asyncMu.Unlock()
	if fn != nil {
		fn(uint32(result), int(arg0))
	}
	return 0
}

// asyncCallbackFunc returns the C function pointer for asyncCallback, creating it
// only once since purego.NewCallback slots are a limited global resource.
func asyncCallbackFunc() uintptr {
	asyncCallbackOnce.Do(func() {
		asyncCallbackPtr = purego.NewCallback(asyncCallback)
	})
	return asyncCallbackPtr
}

// registerCompletion records a completion func and returns its refCon id.
func registerCompletion(fn func(result uint32, n int)) CompletionID {
	asyncMu.Lock()
	defer asyncMu.Unlock()
	asyncNextID++
	id := asyncNextID
	asyncPending[id] = fn
	return id
}

// unregisterCompletion removes a pending completion that will never be
// delivered: its submit failed, or its transfer was force-completed (Forget).
func unregisterCompletion(id CompletionID) {
	asyncMu.Lock()
	delete(asyncPending, id)
	asyncMu.Unlock()
}

// runLoop owns a CFRunLoop on a dedicated, OS-thread-locked goroutine. The
// device's and its interfaces' async event sources are added to it, and IOUSBLib
// delivers completions by running the loop. Each Device and each HotplugReader
// owns one.
type runLoop struct {
	startOnce sync.Once

	// mu also serializes every CF call on ref, so stop cannot release it while
	// another call is using it.
	mu      sync.Mutex
	ref     uintptr // retained CFRunLoopRef; set after start, 0 once released
	stopped bool
	done    chan struct{}
}

// runLoopTickSeconds bounds each CFRunLoopRunInMode call so the loop rechecks the
// stop flag periodically; CFRunLoopStop also wakes it immediately.
const runLoopTickSeconds = 0.25

// start launches the run-loop thread and adds an event source, which keeps the
// loop alive and delivers completions. It blocks until the loop is running.
func (r *runLoop) start(source uintptr) {
	r.startOnce.Do(func() {
		r.done = make(chan struct{})
		ready := make(chan struct{})
		go func() {
			// A CFRunLoop is per-thread, so this goroutine stays locked to its OS
			// thread for the loop's lifetime; the thread is torn down when the
			// goroutine returns.
			runtime.LockOSThread()
			// Retained so the ref stays valid for stop after this thread, which
			// owns the run loop, has exited and freed it.
			ref := cfRetain(cfRunLoopGetCurrent())
			cfRunLoopAddSource(ref, source, kCFRunLoopDefaultMode)
			r.mu.Lock()
			r.ref = ref
			r.mu.Unlock()
			close(ready)
			for {
				r.mu.Lock()
				stopped := r.stopped
				r.mu.Unlock()
				if stopped {
					break
				}
				cfRunLoopRunInMode(kCFRunLoopDefaultMode, runLoopTickSeconds, false)
			}
			close(r.done)
		}()
		<-ready
	})
}

// addSource adds another event source, such as a newly claimed interface's, and
// wakes the loop so it takes effect immediately.
func (r *runLoop) addSource(source uintptr) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ref == 0 || r.stopped || source == 0 {
		return
	}
	cfRunLoopAddSource(r.ref, source, kCFRunLoopDefaultMode)
	cfRunLoopWakeUp(r.ref)
}

// removeSource removes an event source added by start or addSource, such as a
// closing interface's.
func (r *runLoop) removeSource(source uintptr) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ref == 0 || source == 0 {
		return
	}
	cfRunLoopRemoveSource(r.ref, source, kCFRunLoopDefaultMode)
}

// stop signals the run-loop thread to exit, waits for it, and releases the
// run-loop reference.
func (r *runLoop) stop() {
	r.mu.Lock()
	ref := r.ref
	if ref == 0 || r.stopped {
		r.mu.Unlock()
		return
	}
	r.stopped = true
	cfRunLoopStop(ref)
	cfRunLoopWakeUp(ref)
	r.mu.Unlock()
	<-r.done
	r.mu.Lock()
	cfRelease(r.ref)
	r.ref = 0
	r.mu.Unlock()
}
