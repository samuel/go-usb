package iokit

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"
)

// IOUSBInterfaceInterface method indices, from IOUSBLib.h.
const (
	vtCreateInterfaceAsyncEventSource = 4
	vtUSBInterfaceOpen                = 8
	vtUSBInterfaceClose               = 9
	vtGetInterfaceNumber              = 17
	vtGetNumEndpoints                 = 19
	vtSetAlternateIface               = 22
	vtGetBusFrameNumber               = 23
	vtGetPipeProperties               = 26
	vtAbortPipe                       = 28
	vtResetPipe                       = 29
	vtClearPipeStall                  = 30
	vtClearPipeStallBothEnds          = 45
	vtReadPipe                        = 31
	vtWritePipe                       = 32
	vtReadPipeAsync                   = 33
	vtWritePipeAsync                  = 34
	vtReadIsochPipeAsync              = 35
	vtWriteIsochPipeAsync             = 36

	// IOUSBInterfaceInterface650 bulk-stream methods. The base indices above are
	// unchanged in 650. The header's iOS-only SetIdlePolicy, OverrideIdlePolicy,
	// and GetInterfaceAsyncNotificationPort entries are absent on macOS, so they
	// do not count toward these indices.
	vtSupportsStreams         = 62
	vtCreateStreams           = 63
	vtGetConfiguredStreams    = 64
	vtReadStreamsPipeAsyncTO  = 67
	vtWriteStreamsPipeAsyncTO = 68
	vtAbortStreamsPipe        = 69
)

// isocFrame mirrors IOUSBIsocFrame, one isochronous packet's status and lengths.
// frReqCount is set before submitting; the kernel fills in frStatus and
// frActCount on completion.
type isocFrame struct {
	frStatus   int32 // IOReturn
	frReqCount uint16
	frActCount uint16
}

// IsoResult is one isochronous packet's outcome.
type IsoResult struct {
	ActualLength int
	Status       uint32 // per-packet IOReturn
}

const kIOUSBFindInterfaceDontCare = 0xFFFF

// ioUSBFindInterfaceRequest mirrors IOUSBFindInterfaceRequest.
type ioUSBFindInterfaceRequest struct {
	bInterfaceClass    uint16
	bInterfaceSubClass uint16
	bInterfaceProtocol uint16
	bAlternateSetting  uint16
}

// pipe maps a discovered endpoint to its IOKit pipe reference.
type pipe struct {
	ref          uint8
	transferType uint8
	maxPacket    uint16
}

// Interface is an opened IOUSBInterfaceInterface for one USB interface. Its pipes
// carry every transfer but control. It is not safe for concurrent use.
type Interface struct {
	iface unsafe.Pointer
	dev   *Device
	num   uint8
	// pipes is keyed by endpoint address, direction bit included.
	pipes map[uint8]pipe
	// source is the async event source on dev's run loop, or 0 if none was
	// added. dev.srcMu guards it.
	source uintptr
}

// OpenInterface opens the interface with the given bInterfaceNumber on the device
// and discovers its pipes. It returns ErrExclusiveAccess when a kernel driver
// already owns the interface.
func (d *Device) OpenInterface(number int) (*Interface, error) {
	req := ioUSBFindInterfaceRequest{
		bInterfaceClass:    kIOUSBFindInterfaceDontCare,
		bInterfaceSubClass: kIOUSBFindInterfaceDontCare,
		bInterfaceProtocol: kIOUSBFindInterfaceDontCare,
		bAlternateSetting:  kIOUSBFindInterfaceDontCare,
	}
	var iter uint32
	kr := callIface(d.dev, vtCreateInterfaceIterator, uintptr(unsafe.Pointer(&req)), uintptr(unsafe.Pointer(&iter)))
	runtime.KeepAlive(&req)
	if kr != kernSuccess {
		return nil, fmt.Errorf("iokit: CreateInterfaceIterator failed: %w", ioReturnError(kr))
	}
	defer ioObjectRelease(iter)

	for {
		svc := ioIteratorNext(iter)
		if svc == 0 {
			return nil, fmt.Errorf("iokit: interface %d not found", number)
		}
		iface, err := createPluginInterface(svc, cfUSBIfaceUserClient, uuidIOUSBInterfaceInterface650)
		ioObjectRelease(svc)
		if err != nil {
			return nil, err
		}
		var num uint8
		if callIface(iface, vtGetInterfaceNumber, uintptr(unsafe.Pointer(&num))) != kernSuccess || int(num) != number {
			releaseIface(iface)
			continue
		}
		if kr := callIface(iface, vtUSBInterfaceOpen); kr != kernSuccess {
			releaseIface(iface)
			return nil, fmt.Errorf("iokit: USBInterfaceOpen(%d) failed: %w", number, ioReturnError(kr))
		}
		in := &Interface{iface: iface, dev: d, num: num, pipes: map[uint8]pipe{}}
		if err := in.discoverPipes(); err != nil {
			_ = in.Close() // cleanup; the discover error is what matters
			return nil, err
		}
		return in, nil
	}
}

// discoverPipes queries each pipe's properties and records its endpoint address.
// Pipe references run from 1; reference 0 is the default control pipe.
func (in *Interface) discoverPipes() error {
	var n uint8
	if kr := callIface(in.iface, vtGetNumEndpoints, uintptr(unsafe.Pointer(&n))); kr != kernSuccess {
		return fmt.Errorf("iokit: GetNumEndpoints failed: %w", ioReturnError(kr))
	}
	for ref := uint8(1); ref <= n; ref++ {
		var direction, number, transferType, interval uint8
		var maxPacket uint16
		kr := callIface(in.iface, vtGetPipeProperties,
			uintptr(ref),
			uintptr(unsafe.Pointer(&direction)),
			uintptr(unsafe.Pointer(&number)),
			uintptr(unsafe.Pointer(&transferType)),
			uintptr(unsafe.Pointer(&maxPacket)),
			uintptr(unsafe.Pointer(&interval)))
		if kr != kernSuccess {
			continue
		}
		// IOKit reports direction as 0 for OUT and 1 for IN.
		addr := number
		if direction == 1 {
			addr |= 0x80
		}
		in.pipes[addr] = pipe{ref: ref, transferType: transferType, maxPacket: maxPacket}
	}
	return nil
}

// Number returns the interface's bInterfaceNumber.
func (in *Interface) Number() int { return int(in.num) }

// Close removes the interface's event source from the run loop, then closes and
// releases the interface.
func (in *Interface) Close() error {
	if in.iface == nil {
		return nil
	}
	in.dev.removeInterfaceSource(in)
	callIface(in.iface, vtUSBInterfaceClose)
	releaseIface(in.iface)
	in.iface = nil
	return nil
}

// pipeFor returns the pipe reference for an endpoint address.
func (in *Interface) pipeFor(endpoint uint8) (uint8, bool) {
	p, ok := in.pipes[endpoint]
	return p.ref, ok
}

// HasEndpoint reports whether the interface has a pipe for an endpoint address,
// so a caller can route a transfer to the interface that owns the endpoint.
func (in *Interface) HasEndpoint(endpoint uint8) bool {
	_, ok := in.pipes[endpoint]
	return ok
}

// Read performs an IN transfer from the endpoint into buf and returns the number
// of bytes read. It blocks until the transfer completes.
func (in *Interface) Read(endpoint uint8, buf []byte) (int, error) {
	ref, ok := in.pipeFor(endpoint)
	if !ok {
		return 0, fmt.Errorf("iokit: no pipe for endpoint %#x on interface %d", endpoint, in.num)
	}
	size := uint32(len(buf))
	var p uintptr
	if len(buf) != 0 {
		p = uintptr(unsafe.Pointer(&buf[0]))
	}
	kr := callIface(in.iface, vtReadPipe, uintptr(ref), p, uintptr(unsafe.Pointer(&size)))
	runtime.KeepAlive(buf)
	if kr != kernSuccess {
		return 0, fmt.Errorf("iokit: ReadPipe(ep %#x) failed: %w", endpoint, ioReturnError(kr))
	}
	return int(size), nil
}

// Write performs an OUT transfer of buf to the endpoint and returns the number of
// bytes written. It blocks until the transfer completes.
func (in *Interface) Write(endpoint uint8, buf []byte) (int, error) {
	ref, ok := in.pipeFor(endpoint)
	if !ok {
		return 0, fmt.Errorf("iokit: no pipe for endpoint %#x on interface %d", endpoint, in.num)
	}
	var p uintptr
	if len(buf) != 0 {
		p = uintptr(unsafe.Pointer(&buf[0]))
	}
	kr := callIface(in.iface, vtWritePipe, uintptr(ref), p, uintptr(len(buf)))
	runtime.KeepAlive(buf)
	if kr != kernSuccess {
		return 0, fmt.Errorf("iokit: WritePipe(ep %#x) failed: %w", endpoint, ioReturnError(kr))
	}
	return len(buf), nil
}

// ClearHalt clears a stall on both ends of the endpoint's pipe: the host side
// and, with a CLEAR_FEATURE(ENDPOINT_HALT) request, the device side, resetting
// the data toggle. This matches Linux USBDEVFS_CLEAR_HALT.
func (in *Interface) ClearHalt(endpoint uint8) error {
	ref, ok := in.pipeFor(endpoint)
	if !ok {
		return fmt.Errorf("iokit: no pipe for endpoint %#x on interface %d", endpoint, in.num)
	}
	if kr := callIface(in.iface, vtClearPipeStallBothEnds, uintptr(ref)); kr != kernSuccess {
		return fmt.Errorf("iokit: ClearPipeStallBothEnds(ep %#x) failed: %w", endpoint, ioReturnError(kr))
	}
	return nil
}

// ResetEndpoint resets the endpoint's data toggle without a device request.
func (in *Interface) ResetEndpoint(endpoint uint8) error {
	ref, ok := in.pipeFor(endpoint)
	if !ok {
		return fmt.Errorf("iokit: no pipe for endpoint %#x on interface %d", endpoint, in.num)
	}
	if kr := callIface(in.iface, vtResetPipe, uintptr(ref)); kr != kernSuccess {
		return fmt.Errorf("iokit: ResetPipe(ep %#x) failed: %w", endpoint, ioReturnError(kr))
	}
	return nil
}

// SetAlternate selects an alternate setting for the interface and rediscovers
// its pipes, since each alternate setting has its own endpoints.
func (in *Interface) SetAlternate(alt int) error {
	if kr := callIface(in.iface, vtSetAlternateIface, uintptr(uint8(alt))); kr != kernSuccess {
		return fmt.Errorf("iokit: SetAlternateInterface(%d) failed: %w", alt, ioReturnError(kr))
	}
	in.pipes = map[uint8]pipe{}
	return in.discoverPipes()
}

// BusFrameNumber returns the current bus frame number, from which an isochronous
// transfer's start frame is scheduled.
func (in *Interface) BusFrameNumber() (uint64, error) {
	var frame, atTime uint64
	if kr := callIface(in.iface, vtGetBusFrameNumber, uintptr(unsafe.Pointer(&frame)), uintptr(unsafe.Pointer(&atTime))); kr != kernSuccess {
		return 0, fmt.Errorf("iokit: GetBusFrameNumber failed: %w", ioReturnError(kr))
	}
	return frame, nil
}

// SubmitIsoch queues an asynchronous isochronous transfer on the endpoint, one
// packet per reqLengths entry, starting at bus frame frameStart, over the
// contiguous buffer buf. done fires on the run-loop thread with the overall
// IOReturn and the per-packet results. The caller must keep buf alive until then.
func (in *Interface) SubmitIsoch(endpoint uint8, buf []byte, frameStart uint64, reqLengths []int, done func(result uint32, packets []IsoResult)) (CompletionID, error) {
	ref, ok := in.pipeFor(endpoint)
	if !ok {
		return 0, fmt.Errorf("iokit: no pipe for endpoint %#x on interface %d", endpoint, in.num)
	}
	if len(reqLengths) == 0 {
		return 0, errors.New("iokit: isoch transfer needs at least one packet")
	}
	frames := make([]isocFrame, len(reqLengths))
	for i, l := range reqLengths {
		frames[i].frReqCount = uint16(l)
	}
	var bp uintptr
	if len(buf) != 0 {
		bp = uintptr(unsafe.Pointer(&buf[0]))
	}
	vtIndex := vtWriteIsochPipeAsync
	if endpoint&0x80 != 0 {
		vtIndex = vtReadIsochPipeAsync
	}
	// The kernel holds &frames[0] until completion. The wrapper reads the frames,
	// and capturing them in a closure stored in the registry keeps the slice on
	// the heap, where assume-no-moving-gc keeps it in place.
	wrapper := func(result uint32, _ int) {
		packets := make([]IsoResult, len(frames))
		for i := range frames {
			packets[i] = IsoResult{ActualLength: int(frames[i].frActCount), Status: uint32(frames[i].frStatus)}
		}
		done(result, packets)
	}
	id := registerCompletion(wrapper)
	// (self, pipeRef, buf, UInt64 frameStart, UInt32 numFrames, IOUSBIsocFrame*, callback, refcon).
	kr := callIface(in.iface, vtIndex,
		uintptr(ref), bp, uintptr(frameStart), uintptr(len(frames)),
		uintptr(unsafe.Pointer(&frames[0])), asyncCallbackFunc(), uintptr(id))
	if kr != kernSuccess {
		unregisterCompletion(id)
		return 0, fmt.Errorf("iokit: isoch transfer (ep %#x) failed: %w", endpoint, ioReturnError(kr))
	}
	return id, nil
}

// SupportsStreams returns the maximum number of bulk streams the endpoint's pipe
// supports, or 0 if it is not a SuperSpeed bulk endpoint.
func (in *Interface) SupportsStreams(endpoint uint8) (uint32, error) {
	ref, ok := in.pipeFor(endpoint)
	if !ok {
		return 0, fmt.Errorf("iokit: no pipe for endpoint %#x on interface %d", endpoint, in.num)
	}
	var maxStreams uint32
	if kr := callIface(in.iface, vtSupportsStreams, uintptr(ref), uintptr(unsafe.Pointer(&maxStreams))); kr != kernSuccess {
		return 0, fmt.Errorf("iokit: SupportsStreams(ep %#x): %w", endpoint, ioReturnError(kr))
	}
	return maxStreams, nil
}

// CreateStreams configures n bulk streams on the endpoint's pipe. Passing 0 frees
// the configured streams.
func (in *Interface) CreateStreams(endpoint uint8, n uint32) error {
	ref, ok := in.pipeFor(endpoint)
	if !ok {
		return fmt.Errorf("iokit: no pipe for endpoint %#x on interface %d", endpoint, in.num)
	}
	if kr := callIface(in.iface, vtCreateStreams, uintptr(ref), uintptr(n)); kr != kernSuccess {
		return fmt.Errorf("iokit: CreateStreams(ep %#x, %d): %w", endpoint, n, ioReturnError(kr))
	}
	return nil
}

// ConfiguredStreams returns how many bulk streams CreateStreams configured on the
// endpoint's pipe.
func (in *Interface) ConfiguredStreams(endpoint uint8) (uint32, error) {
	ref, ok := in.pipeFor(endpoint)
	if !ok {
		return 0, fmt.Errorf("iokit: no pipe for endpoint %#x on interface %d", endpoint, in.num)
	}
	var n uint32
	if kr := callIface(in.iface, vtGetConfiguredStreams, uintptr(ref), uintptr(unsafe.Pointer(&n))); kr != kernSuccess {
		return 0, fmt.Errorf("iokit: GetConfiguredStreams(ep %#x): %w", endpoint, ioReturnError(kr))
	}
	return n, nil
}

// SubmitStreamRead queues an asynchronous IN transfer on one stream of the
// endpoint's pipe. The stream must have been configured with CreateStreams.
func (in *Interface) SubmitStreamRead(endpoint uint8, streamID uint32, buf []byte, done func(result uint32, n int)) (CompletionID, error) {
	return in.submitStream(vtReadStreamsPipeAsyncTO, endpoint, streamID, buf, done)
}

func (in *Interface) SubmitStreamWrite(endpoint uint8, streamID uint32, buf []byte, done func(result uint32, n int)) (CompletionID, error) {
	return in.submitStream(vtWriteStreamsPipeAsyncTO, endpoint, streamID, buf, done)
}

func (in *Interface) submitStream(vtIndex int, endpoint uint8, streamID uint32, buf []byte, done func(result uint32, n int)) (CompletionID, error) {
	ref, ok := in.pipeFor(endpoint)
	if !ok {
		return 0, fmt.Errorf("iokit: no pipe for endpoint %#x on interface %d", endpoint, in.num)
	}
	var bp uintptr
	if len(buf) != 0 {
		bp = uintptr(unsafe.Pointer(&buf[0]))
	}
	id := registerCompletion(done)
	// (self, pipeRef, streamID, buf, size, noDataTimeout, completionTimeout, callback, refcon).
	kr := callIface(in.iface, vtIndex,
		uintptr(ref), uintptr(streamID), bp, uintptr(uint32(len(buf))), 0, 0,
		asyncCallbackFunc(), uintptr(id))
	if kr != kernSuccess {
		unregisterCompletion(id)
		return 0, fmt.Errorf("iokit: stream transfer (ep %#x stream %d) failed: %w", endpoint, streamID, ioReturnError(kr))
	}
	return id, nil
}

// AbortStreams aborts every in-flight transfer on one stream of the endpoint's
// pipe.
func (in *Interface) AbortStreams(endpoint uint8, streamID uint32) error {
	ref, ok := in.pipeFor(endpoint)
	if !ok {
		return fmt.Errorf("iokit: no pipe for endpoint %#x on interface %d", endpoint, in.num)
	}
	if kr := callIface(in.iface, vtAbortStreamsPipe, uintptr(ref), uintptr(streamID)); kr != kernSuccess {
		return fmt.Errorf("iokit: AbortStreamsPipe(ep %#x stream %d): %w", endpoint, streamID, ioReturnError(kr))
	}
	return nil
}

// CreateAsyncEventSource creates the interface's CFRunLoopSource, which must be
// added to a run loop before async pipe transfers deliver completions.
func (in *Interface) CreateAsyncEventSource() (uintptr, error) {
	var source uintptr
	if kr := callIface(in.iface, vtCreateInterfaceAsyncEventSource, uintptr(unsafe.Pointer(&source))); kr != kernSuccess {
		return 0, fmt.Errorf("iokit: CreateInterfaceAsyncEventSource failed: %w", ioReturnError(kr))
	}
	return source, nil
}

// SubmitRead queues an asynchronous IN transfer. done runs on the run-loop thread
// with the IOReturn and the bytes read; the caller must keep buf alive, on the
// heap, until then.
func (in *Interface) SubmitRead(endpoint uint8, buf []byte, done func(result uint32, n int)) (CompletionID, error) {
	return in.submitPipe(vtReadPipeAsync, endpoint, buf, done)
}

// SubmitWrite queues an asynchronous OUT transfer of buf, with the same
// requirements as SubmitRead.
func (in *Interface) SubmitWrite(endpoint uint8, buf []byte, done func(result uint32, n int)) (CompletionID, error) {
	return in.submitPipe(vtWritePipeAsync, endpoint, buf, done)
}

func (in *Interface) submitPipe(vtIndex int, endpoint uint8, buf []byte, done func(result uint32, n int)) (CompletionID, error) {
	ref, ok := in.pipeFor(endpoint)
	if !ok {
		return 0, fmt.Errorf("iokit: no pipe for endpoint %#x on interface %d", endpoint, in.num)
	}
	var p uintptr
	if len(buf) != 0 {
		p = uintptr(unsafe.Pointer(&buf[0]))
	}
	id := registerCompletion(done)
	// ReadPipeAsync/WritePipeAsync(self, pipeRef, buf, size, callback, refCon).
	kr := callIface(in.iface, vtIndex, uintptr(ref), p, uintptr(uint32(len(buf))), asyncCallbackFunc(), uintptr(id))
	if kr != kernSuccess {
		unregisterCompletion(id)
		return 0, fmt.Errorf("iokit: async pipe transfer (ep %#x) failed: %w", endpoint, ioReturnError(kr))
	}
	return id, nil
}

// AbortPipe aborts every in-flight transfer on the endpoint's pipe. Each
// completes with kIOReturnAborted.
func (in *Interface) AbortPipe(endpoint uint8) error {
	ref, ok := in.pipeFor(endpoint)
	if !ok {
		return fmt.Errorf("iokit: no pipe for endpoint %#x on interface %d", endpoint, in.num)
	}
	if kr := callIface(in.iface, vtAbortPipe, uintptr(ref)); kr != kernSuccess {
		return fmt.Errorf("iokit: AbortPipe(ep %#x) failed: %w", endpoint, ioReturnError(kr))
	}
	return nil
}
