package iokit

import (
	"encoding/binary"
	"fmt"
	"os"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"samuelks.com/usb/internal/usberr"
)

// IOReturn codes, from IOReturn.h, usb/USB.h, and
// usb/IOUSBHostFamilyDefinitions.h. abi_golden_darwin_test.go pins them.
const (
	ReturnSuccess         uint32 = 0x00000000 // kIOReturnSuccess
	ReturnNoDevice        uint32 = 0xe00002c0 // kIOReturnNoDevice
	ReturnNotPrivileged   uint32 = 0xe00002c1 // kIOReturnNotPrivileged
	ReturnExclusiveAccess uint32 = 0xe00002c5 // kIOReturnExclusiveAccess
	ReturnBusy            uint32 = 0xe00002d5 // kIOReturnBusy
	ReturnNotPermitted    uint32 = 0xe00002e2 // kIOReturnNotPermitted
	ReturnTimeout         uint32 = 0xe00002d6 // kIOReturnTimeout
	ReturnUnderrun        uint32 = 0xe00002e7 // kIOReturnUnderrun
	ReturnOverrun         uint32 = 0xe00002e8 // kIOReturnOverrun
	ReturnAborted         uint32 = 0xe00002eb // kIOReturnAborted
	ReturnNotResponding   uint32 = 0xe00002ed // kIOReturnNotResponding

	USBPipeStalled         uint32 = 0xe000404f // kIOUSBPipeStalled
	USBTransactionReturned uint32 = 0xe0004050 // kIOUSBTransactionReturned
	USBTransactionTimeout  uint32 = 0xe0004051 // kIOUSBTransactionTimeout
	USBHostPipeStalled     uint32 = 0xe0005000 // kUSBHostReturnPipeStalled
)

// ReturnError is a failed IOReturn. errors.Is matches it against the usb
// sentinel its code stands for, if any.
type ReturnError uint32

func (e ReturnError) Error() string { return fmt.Sprintf("IOReturn %#x", uint32(e)) }

// Unwrap returns the usb sentinel for the code, or nil.
func (e ReturnError) Unwrap() error {
	switch uint32(e) {
	case ReturnNoDevice, ReturnNotResponding:
		return usberr.ErrNoDevice
	case ReturnExclusiveAccess, ReturnNotPrivileged, ReturnNotPermitted:
		return usberr.ErrAccess
	case ReturnBusy:
		return usberr.ErrBusy
	case ReturnTimeout, USBTransactionTimeout:
		return usberr.ErrTimeout
	case USBPipeStalled, USBHostPipeStalled:
		return usberr.ErrTransferStall
	default:
		return nil
	}
}

// ioReturnError maps an IOReturn to a ReturnError, or nil for success.
func ioReturnError(kr int32) error {
	if uint32(kr) == ReturnSuccess {
		return nil
	}
	return ReturnError(kr)
}

// IOUSBLib is reached through IOKit's CFPlugIn (COM) mechanism:
// IOCreatePlugInInterfaceForService turns a service into a plugin, then
// QueryInterface hands back a COM interface, a pointer to a pointer to a vtable
// of function pointers. Those pointers are called with purego.SyscallN, passing
// the interface pointer itself as the implicit "self" first argument. The vtable
// layouts below come from IOUSBLib.h and are stable ABI.
//
// The IUNKNOWN_C_GUTS prefix occupies indices 0 to 3 (_reserved, QueryInterface,
// AddRef, Release); an interface's own methods start at index 4.
const (
	vtQueryInterface = 1
	vtRelease        = 3

	// IOUSBDeviceInterface method indices.
	vtCreateDeviceAsyncEventSource  = 4
	vtUSBDeviceOpen                 = 8
	vtUSBDeviceClose                = 9
	vtGetDeviceAddress              = 16
	vtGetDeviceSpeed                = 18
	vtGetConfigurationDescriptorPtr = 21
	vtGetConfiguration              = 22
	vtSetConfiguration              = 23
	vtResetDevice                   = 25
	vtCreateInterfaceIterator       = 28

	// vtDeviceRequestAsyncTO is the asynchronous, timeout-bearing control request.
	// Control transfers use it and wait on the run loop for the completion,
	// because the modern IOUSBHost stack does not reliably complete the
	// synchronous DeviceRequest variants: they return kIOUSBTransactionTimeout
	// even as data moves on the bus.
	vtDeviceRequestAsyncTO = 31

	// vtUSBDeviceAbortPipeZero aborts the transfers queued on endpoint zero.
	vtUSBDeviceAbortPipeZero = 33

	vtUSBDeviceReEnumerate = 37
)

// USBDeviceReEnumerate options, from USB.h's USBReEnumerateOptions.
const (
	// ReEnumerateCapture terminates the kernel drivers of the device and of
	// its interfaces, except mass-storage interfaces, so a user client can
	// claim them.
	ReEnumerateCapture uint32 = 1 << 30
	// ReEnumerateRelease returns a captured device to the system, which
	// reloads its drivers.
	ReEnumerateRelease uint32 = 1 << 29
)

// controlTimeoutMs bounds a Control call through the request's no-data and
// completion timeouts. A standard request completes in milliseconds, so this
// only guards against a wedged device.
const controlTimeoutMs = 1000

// maxControlLength is the largest data stage a control transfer can carry: its
// length travels in the 16-bit wLength field.
const maxControlLength = 0xFFFF

// Well-known CFUUID byte sequences. The plugin type UUIDs are needed as a
// CFUUIDRef for IOCreatePlugInInterfaceForService, the interface ID UUIDs as raw
// CFUUIDBytes for QueryInterface.
var (
	uuidCFPlugInInterface     = [16]byte{0xC2, 0x44, 0xE8, 0x58, 0x10, 0x9C, 0x11, 0xD4, 0x91, 0xD4, 0x00, 0x50, 0xE4, 0xC6, 0x42, 0x6F}
	uuidIOUSBDeviceUserClient = [16]byte{0x9D, 0xC7, 0xB7, 0x80, 0x9E, 0xC0, 0x11, 0xD4, 0xA5, 0x4F, 0x00, 0x0A, 0x27, 0x05, 0x28, 0x61}
	// kIOUSBDeviceInterfaceID500, macOS 10.7.3 and later. Requested instead of
	// the base interface for DeviceRequestAsyncTO, USBDeviceAbortPipeZero (182),
	// and USBDeviceReEnumerate (187). COM only appends, so the base method
	// indices are unchanged.
	uuidIOUSBDeviceInterface   = [16]byte{0xA3, 0x3C, 0xF0, 0x47, 0x4B, 0x5B, 0x48, 0xE2, 0xB5, 0x7D, 0x02, 0x07, 0xFC, 0xEA, 0xE1, 0x3B}
	uuidIOUSBInterfaceUserClnt = [16]byte{0x2D, 0x97, 0x86, 0xC6, 0x9E, 0xF3, 0x11, 0xD4, 0xAD, 0x51, 0x00, 0x0A, 0x27, 0x05, 0x28, 0x61}
	// kIOUSBInterfaceInterfaceID650, macOS 10.9 and later. A strict superset of
	// the base interface that also exposes the isochronous and bulk-stream
	// methods, so one interface object serves every transfer type.
	uuidIOUSBInterfaceInterface650 = [16]byte{0x08, 0x15, 0x1A, 0x89, 0x80, 0x81, 0x40, 0x87, 0x8F, 0x9E, 0x0A, 0xFE, 0xDF, 0xDB, 0x5D, 0x9F}
)

// CFUUIDRefs created once from the byte sequences above.
var (
	cfPlugInInterfaceID   uintptr
	cfUSBDeviceUserClient uintptr
	cfUSBIfaceUserClient  uintptr
)

func cfUUID(b [16]byte) uintptr {
	return cfUUIDGetConstantUUIDWithBytes(0, b[0], b[1], b[2], b[3], b[4], b[5], b[6], b[7], b[8], b[9], b[10], b[11], b[12], b[13], b[14], b[15])
}

func initUUIDs() {
	cfPlugInInterfaceID = cfUUID(uuidCFPlugInInterface)
	cfUSBDeviceUserClient = cfUUID(uuidIOUSBDeviceUserClient)
	cfUSBIfaceUserClient = cfUUID(uuidIOUSBInterfaceUserClnt)
}

// vtable returns the function pointer at an index of a COM interface's vtable.
// The offset uses unsafe.Add so it does not trip vet's unsafeptr check, which
// fires on uintptr arithmetic inside an unsafe.Pointer conversion.
func vtable(iface unsafe.Pointer, index int) uintptr {
	vptr := *(*unsafe.Pointer)(iface)
	return *(*uintptr)(unsafe.Add(vptr, uintptr(index)*unsafe.Sizeof(uintptr(0))))
}

// callIface invokes a vtable method on iface, which is passed as "self", and
// returns the IOReturn.
func callIface(iface unsafe.Pointer, index int, args ...uintptr) int32 {
	all := make([]uintptr, 0, len(args)+1)
	all = append(all, uintptr(iface))
	all = append(all, args...)
	r1, _, _ := purego.SyscallN(vtable(iface, index), all...)
	return int32(r1)
}

// releaseIface calls COM Release on an interface.
func releaseIface(iface unsafe.Pointer) {
	if iface != nil {
		callIface(iface, vtRelease)
	}
}

// queryInterface invokes COM QueryInterface(iface, iid, &out). The CFUUIDBytes are
// passed by value, which the ABI delivers in two registers, so the 16 bytes are
// split into two arguments.
func queryInterface(iface unsafe.Pointer, iid [16]byte) (unsafe.Pointer, int32) {
	// CFUUIDBytes is the 16 UUID bytes in order. macOS runs only on
	// little-endian architectures.
	lo := binary.LittleEndian.Uint64(iid[0:8])
	hi := binary.LittleEndian.Uint64(iid[8:16])
	var out unsafe.Pointer
	r1, _, _ := purego.SyscallN(vtable(iface, vtQueryInterface), uintptr(iface), uintptr(lo), uintptr(hi), uintptr(unsafe.Pointer(&out)))
	return out, int32(r1)
}

// createPluginInterface turns an io_service_t into a COM interface by creating
// the CFPlugIn of plugInType and querying it for iid.
func createPluginInterface(service uint32, plugInType uintptr, iid [16]byte) (unsafe.Pointer, error) {
	var plugin unsafe.Pointer
	var score int32
	if kr := ioCreatePlugInInterface(service, plugInType, cfPlugInInterfaceID, &plugin, &score); kr != 0 || plugin == nil {
		return nil, fmt.Errorf("iokit: IOCreatePlugInInterfaceForService failed: %w", ioReturnError(kr))
	}
	defer releaseIface(plugin)
	iface, hr := queryInterface(plugin, iid)
	if hr != 0 || iface == nil {
		return nil, fmt.Errorf("iokit: QueryInterface failed: HRESULT %#x", uint32(hr))
	}
	return iface, nil
}

// ioUSBDevRequestTO mirrors IOUSBDevRequestTO, the timeout-bearing form of
// IOUSBDevRequest. IOKit reads its fields in host order.
type ioUSBDevRequestTO struct {
	bmRequestType     uint8
	bRequest          uint8
	wValue            uint16
	wIndex            uint16
	wLength           uint16
	pData             uintptr
	wLenDone          uint32
	noDataTimeout     uint32
	completionTimeout uint32
}

// Device is an IOUSBDeviceInterface. It is not safe for concurrent use.
type Device struct {
	dev     unsafe.Pointer // IOUSBDeviceInterface**
	loc     uint32         // locationID
	entryID uint64         // the IOUSBHostDevice's registry entry ID
	// opened reports whether USBDeviceOpen succeeded. Without it the device
	// still serves control transfers and queries, but not configuration
	// changes or a reset.
	opened bool

	// Async completion machinery, started lazily on the first async submit.
	asyncOnce sync.Once
	asyncErr  error
	rl        *runLoop
	srcMu     sync.Mutex // guards each Interface's source
}

// OpenDevice opens the device with the given locationID for device requests. The
// returned Device must be closed.
//
// When another client already has the device open, USBDeviceOpen reports
// exclusive access. As libusb does, OpenDevice then keeps the unopened
// interface, which still serves control transfers on endpoint zero and queries;
// Opened reports false.
func OpenDevice(locationID uint32) (*Device, error) {
	if err := load(); err != nil {
		return nil, err
	}
	svc := findServiceByLocationID(locationID)
	if svc == 0 {
		return nil, fmt.Errorf("iokit: no USB device with locationID %#x: %w", locationID, usberr.ErrNoDevice)
	}
	defer svc.Release()

	iface, err := createPluginInterface(uint32(svc), cfUSBDeviceUserClient, uuidIOUSBDeviceInterface)
	if err != nil {
		return nil, err
	}
	d := &Device{dev: iface, loc: locationID, entryID: registryEntryID(svc), opened: true}
	if kr := callIface(iface, vtUSBDeviceOpen); kr != kernSuccess {
		if uint32(kr) != ReturnExclusiveAccess {
			releaseIface(iface)
			return nil, fmt.Errorf("iokit: USBDeviceOpen failed: %w", ioReturnError(kr))
		}
		d.opened = false
	}
	return d, nil
}

// EntryID returns the registry entry ID of the device's IOUSBHostDevice. It
// changes when the device re-enumerates.
func (d *Device) EntryID() uint64 { return d.entryID }

// Opened reports whether the device was opened exclusively. See OpenDevice.
func (d *Device) Opened() bool { return d.opened }

// Close stops the async run loop and closes and releases the device interface.
func (d *Device) Close() error {
	if d.dev == nil {
		return nil
	}
	if d.rl != nil {
		d.rl.stop()
	}
	if d.opened {
		callIface(d.dev, vtUSBDeviceClose)
	}
	releaseIface(d.dev)
	d.dev = nil
	return nil
}

// EnsureInterfaceAsync starts the async run loop and adds the interface's event
// source to it, so async transfers on its pipes deliver completions. It is
// idempotent per interface.
func (d *Device) EnsureInterfaceAsync(in *Interface) error {
	if err := d.startAsync(); err != nil {
		return err
	}
	d.srcMu.Lock()
	defer d.srcMu.Unlock()
	if in.source != 0 {
		return nil
	}
	source, err := in.CreateAsyncEventSource()
	if err != nil {
		return err
	}
	d.rl.addSource(source)
	in.source = source
	return nil
}

// removeInterfaceSource takes a closing interface's event source off the run
// loop. The source belongs to the interface and is not released here.
func (d *Device) removeInterfaceSource(in *Interface) {
	d.srcMu.Lock()
	defer d.srcMu.Unlock()
	if in.source == 0 {
		return
	}
	if d.rl != nil {
		d.rl.removeSource(in.source)
	}
	in.source = 0
}

// startAsync creates the device's async event source and starts the run-loop
// thread. The device source keeps the loop alive; EnsureInterfaceAsync adds the
// interface sources.
func (d *Device) startAsync() error {
	d.asyncOnce.Do(func() {
		source, err := d.createAsyncEventSource()
		if err != nil {
			d.asyncErr = err
			return
		}
		d.rl = &runLoop{}
		d.rl.start(source)
	})
	return d.asyncErr
}

// SubmitControl queues an asynchronous control transfer on endpoint zero. data
// is the optional data stage buffer, and its length is the request's wLength.
// timeoutMs bounds both the wait for data and the whole request; 0 means no
// timeout. done runs on the run-loop thread with the IOReturn and the bytes
// transferred.
func (d *Device) SubmitControl(requestType, request byte, value, index uint16, data []byte, timeoutMs uint32, done func(result uint32, n int)) (CompletionID, error) {
	if len(data) > maxControlLength {
		return 0, fmt.Errorf("iokit: control data length %d exceeds wLength max %d", len(data), maxControlLength)
	}
	// The transfer completes on the run loop.
	if err := d.startAsync(); err != nil {
		return 0, err
	}

	// IOKit holds the request block and data buffer by raw address until the
	// completion fires. Registering cr.complete stores cr in the global
	// registry, so cr, and through cr.data the caller's buffer, live on the
	// heap, where assume-no-moving-gc keeps them in place. No runtime.Pinner is
	// needed.
	cr := &controlRequest{
		req: ioUSBDevRequestTO{
			bmRequestType:     requestType,
			bRequest:          request,
			wValue:            value,
			wIndex:            index,
			wLength:           uint16(len(data)),
			noDataTimeout:     timeoutMs,
			completionTimeout: timeoutMs,
		},
		data: data,
		done: done,
	}
	if len(data) != 0 {
		cr.req.pData = uintptr(unsafe.Pointer(&data[0]))
	}
	id := registerCompletion(cr.complete)

	// DeviceRequestAsyncTO(self, req, callback, refCon).
	kr := callIface(d.dev, vtDeviceRequestAsyncTO, uintptr(unsafe.Pointer(&cr.req)), asyncCallbackFunc(), uintptr(id))
	runtime.KeepAlive(cr)
	if kr != kernSuccess {
		unregisterCompletion(id)
		return 0, fmt.Errorf("iokit: DeviceRequestAsyncTO failed: %w", ioReturnError(kr))
	}
	return id, nil
}

// AbortControl aborts every control transfer queued on endpoint zero. Each
// completes with kIOReturnAborted.
func (d *Device) AbortControl() error {
	if kr := callIface(d.dev, vtUSBDeviceAbortPipeZero); kr != kernSuccess {
		return fmt.Errorf("iokit: USBDeviceAbortPipeZero failed: %w", ioReturnError(kr))
	}
	return nil
}

// Control performs a control transfer on endpoint zero, bounded by
// controlTimeoutMs, and returns the number of bytes transferred. It blocks the
// calling goroutine; the usb package uses SubmitControl instead so it can wait
// without holding its handle lock.
func (d *Device) Control(requestType, request byte, value, index uint16, data []byte) (int, error) {
	type result struct {
		status uint32
		n      int
	}
	ch := make(chan result, 1)
	if _, err := d.SubmitControl(requestType, request, value, index, data, controlTimeoutMs,
		func(status uint32, n int) { ch <- result{status, n} }); err != nil {
		return 0, err
	}
	res := <-ch
	if res.status != uint32(kernSuccess) {
		return 0, fmt.Errorf("iokit: DeviceRequest failed: %w", ioReturnError(int32(res.status)))
	}
	return res.n, nil
}

// controlRequest is one in-flight asynchronous control transfer.
type controlRequest struct {
	req  ioUSBDevRequestTO
	data []byte // the data stage buffer req.pData points into
	done func(result uint32, n int)
}

func (cr *controlRequest) complete(status uint32, n int) { cr.done(status, n) }

// GetConfiguration returns the device's current bConfigurationValue.
func (d *Device) GetConfiguration() (uint8, error) {
	var cfg uint8
	if kr := callIface(d.dev, vtGetConfiguration, uintptr(unsafe.Pointer(&cfg))); kr != kernSuccess {
		return 0, fmt.Errorf("iokit: GetConfiguration failed: %w", ioReturnError(kr))
	}
	return cfg, nil
}

// Speed returns the device's kUSBDeviceSpeed* value.
func (d *Device) Speed() (uint8, error) {
	var speed uint8
	if kr := callIface(d.dev, vtGetDeviceSpeed, uintptr(unsafe.Pointer(&speed))); kr != kernSuccess {
		return 0, fmt.Errorf("iokit: GetDeviceSpeed failed: %w", ioReturnError(kr))
	}
	return speed, nil
}

// Address returns the device's address on its bus.
func (d *Device) Address() (uint16, error) {
	var addr uint16
	if kr := callIface(d.dev, vtGetDeviceAddress, uintptr(unsafe.Pointer(&addr))); kr != kernSuccess {
		return 0, fmt.Errorf("iokit: GetDeviceAddress failed: %w", ioReturnError(kr))
	}
	return addr, nil
}

// InterfaceOwner returns the client holding the device's interface ifaceNum
// open, from the IOUSBHostInterface's UsbExclusiveOwner property: a driver's
// name, or "pid N, name" for a user process. It returns "" when no client
// does.
func (d *Device) InterfaceOwner(ifaceNum int) (string, error) {
	svc := findServiceByLocationID(d.loc)
	if svc == 0 {
		return "", fmt.Errorf("iokit: no USB device with locationID %#x: %w", d.loc, usberr.ErrNoDevice)
	}
	defer svc.Release()
	ifaces, err := retryRegistry(func() ([]InterfaceNode, error) { return collectInterfaces(svc) })
	if err != nil {
		return "", fmt.Errorf("iokit: read interfaces: %w", err)
	}
	for _, in := range ifaces {
		if n, ok := in.Properties["bInterfaceNumber"].(int64); ok && n == int64(ifaceNum) {
			owner, _ := in.Properties["UsbExclusiveOwner"].(string)
			return owner, nil
		}
	}
	return "", fmt.Errorf("iokit: device has no interface %d", ifaceNum)
}

// SetConfiguration selects the active configuration by bConfigurationValue.
func (d *Device) SetConfiguration(cfg uint8) error {
	if kr := callIface(d.dev, vtSetConfiguration, uintptr(cfg)); kr != kernSuccess {
		return fmt.Errorf("iokit: SetConfiguration failed: %w", ioReturnError(kr))
	}
	return nil
}

// ReEnumerate calls USBDeviceReEnumerate. With no capture option the device
// re-enumerates as if unplugged and plugged back in, invalidating this Device
// and its interfaces. ReEnumerateCapture terminates the device's drivers but
// keeps the device object (same EntryID); ReEnumerateRelease re-enumerates it
// with its drivers. Capture and release need not have the device open, but the
// process must run as root or hold the com.apple.vm.device-access entitlement
// (see CaptureAllowed); without either, IOKit reports success and does nothing.
func (d *Device) ReEnumerate(options uint32) error {
	if options&(ReEnumerateCapture|ReEnumerateRelease) != 0 && os.Geteuid() != 0 {
		// An entitled process must have the device authorized first.
		if err := d.authorize(); err != nil {
			return err
		}
	}
	if kr := callIface(d.dev, vtUSBDeviceReEnumerate, uintptr(options)); kr != kernSuccess {
		return fmt.Errorf("iokit: USBDeviceReEnumerate failed: %w", ioReturnError(kr))
	}
	return nil
}

// Reset issues a port reset. The system re-enumerates the device, so the handle
// may become invalid.
func (d *Device) Reset() error {
	if kr := callIface(d.dev, vtResetDevice); kr != kernSuccess {
		return fmt.Errorf("iokit: ResetDevice failed: %w", ioReturnError(kr))
	}
	return nil
}

// createAsyncEventSource creates the device's CFRunLoopSource, which delivers
// completions for async device requests. Async pipe transfers use the
// interface's own source instead.
func (d *Device) createAsyncEventSource() (uintptr, error) {
	var source uintptr
	if kr := callIface(d.dev, vtCreateDeviceAsyncEventSource, uintptr(unsafe.Pointer(&source))); kr != kernSuccess {
		return 0, fmt.Errorf("iokit: CreateDeviceAsyncEventSource failed: %w", ioReturnError(kr))
	}
	return source, nil
}
