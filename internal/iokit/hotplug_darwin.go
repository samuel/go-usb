package iokit

import (
	"errors"
	"sync"

	"github.com/ebitengine/purego"
	ioreg "samuelks.com/iokit"
)

// IOKit service-notification constants.
const (
	kIOFirstMatchNotification = "IOServiceFirstMatch"
	kIOTerminatedNotification = "IOServiceTerminate"
)

var (
	ioNotificationPortCreate           func(mainPort uint32) uintptr
	ioNotificationPortGetRunLoopSource func(port uintptr) uintptr
	ioNotificationPortDestroy          func(port uintptr)
	ioServiceAddMatchingNotification   func(port uintptr, notificationType string, matching uintptr, callback uintptr, refcon uintptr, existing *uint32) int32
)

func registerHotplug(io uintptr) {
	purego.RegisterLibFunc(&ioNotificationPortCreate, io, "IONotificationPortCreate")
	purego.RegisterLibFunc(&ioNotificationPortGetRunLoopSource, io, "IONotificationPortGetRunLoopSource")
	purego.RegisterLibFunc(&ioNotificationPortDestroy, io, "IONotificationPortDestroy")
	purego.RegisterLibFunc(&ioServiceAddMatchingNotification, io, "IOServiceAddMatchingNotification")
}

// Notification dispatch. IOKit calls one C callback with the registered refCon
// and the notification iterator. The refCon is an integer id into the registry of
// drain handlers below, never a Go pointer.
var (
	hpCallbackOnce sync.Once
	hpCallbackPtr  uintptr

	hpMu       sync.Mutex
	hpHandlers = map[uint64]func(iter uint32){}
	hpNextID   uint64
)

func hpCallback(refcon, iterator uintptr) uintptr {
	hpMu.Lock()
	fn := hpHandlers[uint64(refcon)]
	hpMu.Unlock()
	if fn != nil {
		fn(uint32(iterator))
	}
	return 0
}

func hpCallbackFunc() uintptr {
	hpCallbackOnce.Do(func() { hpCallbackPtr = purego.NewCallback(hpCallback) })
	return hpCallbackPtr
}

func registerHandler(fn func(iter uint32)) uint64 {
	hpMu.Lock()
	defer hpMu.Unlock()
	hpNextID++
	id := hpNextID
	hpHandlers[id] = fn
	return id
}

func unregisterHandler(id uint64) {
	hpMu.Lock()
	delete(hpHandlers, id)
	hpMu.Unlock()
}

// HotplugDevice identifies a device in an arrival or removal notification.
type HotplugDevice struct {
	VendorID   uint16
	ProductID  uint16
	Class      uint8
	BusNum     int
	DevNum     int
	LocationID uint32
}

// HotplugReader delivers device arrivals and removals from IOKit matching
// notifications, on a dedicated CFRunLoop thread.
type HotplugReader struct {
	rl              *runLoop
	port            uintptr
	addIter, rmIter uint32
	addID, rmID     uint64
}

// NewHotplugReader registers for IOUSBHostDevice arrival and removal
// notifications, delivering each through onArrive or onLeave on the run-loop
// thread. The devices already present are returned as the second result rather
// than delivered as arrivals; draining them is what arms the notification.
func NewHotplugReader(onArrive, onLeave func(HotplugDevice)) (*HotplugReader, []HotplugDevice, error) {
	if err := load(); err != nil {
		return nil, nil, err
	}
	port := ioNotificationPortCreate(kIOMainPortDefault)
	if port == 0 {
		return nil, nil, errors.New("iokit: IONotificationPortCreate failed")
	}
	r := &HotplugReader{port: port}

	drain := func(iter uint32, emit func(HotplugDevice)) {
		for {
			svc := ioreg.Object(iter).Next()
			if svc == 0 {
				return
			}
			d := hotplugDeviceFromService(svc)
			svc.Release()
			emit(d)
		}
	}
	r.addID = registerHandler(func(iter uint32) { drain(iter, onArrive) })
	r.rmID = registerHandler(func(iter uint32) { drain(iter, onLeave) })

	// Each registration consumes one matching-dictionary reference.
	if kr := ioServiceAddMatchingNotification(port, kIOFirstMatchNotification, deviceMatching(), hpCallbackFunc(), uintptr(r.addID), &r.addIter); kr != kernSuccess {
		_ = r.Stop() // cleanup on the error path
		return nil, nil, ioReturnError(kr)
	}
	if kr := ioServiceAddMatchingNotification(port, kIOTerminatedNotification, deviceMatching(), hpCallbackFunc(), uintptr(r.rmID), &r.rmIter); kr != kernSuccess {
		_ = r.Stop() // cleanup on the error path
		return nil, nil, ioReturnError(kr)
	}

	// Draining the first-match iterator yields the currently present devices and
	// arms the notification for future arrivals.
	var existing []HotplugDevice
	for {
		svc := ioreg.Object(r.addIter).Next()
		if svc == 0 {
			break
		}
		existing = append(existing, hotplugDeviceFromService(svc))
		svc.Release()
	}
	// Arm the terminate notification; its iterator starts empty.
	for {
		svc := ioreg.Object(r.rmIter).Next()
		if svc == 0 {
			break
		}
		svc.Release()
	}

	r.rl = &runLoop{}
	r.rl.start(ioNotificationPortGetRunLoopSource(port))
	return r, existing, nil
}

// Stop stops the run loop, releases the notification iterators, and destroys the
// notification port. It is idempotent.
func (r *HotplugReader) Stop() error {
	if r.rl != nil {
		r.rl.stop()
		r.rl = nil
	}
	unregisterHandler(r.addID)
	unregisterHandler(r.rmID)
	if r.addIter != 0 {
		ioreg.Object(r.addIter).Release()
		r.addIter = 0
	}
	if r.rmIter != 0 {
		ioreg.Object(r.rmIter).Release()
		r.rmIter = 0
	}
	if r.port != 0 {
		ioNotificationPortDestroy(r.port)
		r.port = 0
	}
	return nil
}

// deviceMatching returns a matching dictionary for IOUSBHostDevice, or 0, which
// makes the registration fail.
func deviceMatching() uintptr {
	m, _ := ioreg.ServiceMatching("IOUSBHostDevice", nil)
	return m
}

// hotplugDeviceFromService reads identifying properties from an IOUSBHostDevice
// service, which may already be terminating. Missing properties read as zero.
func hotplugDeviceFromService(svc ioreg.Object) HotplugDevice {
	p := svc.Properties()
	loc := uint32(propI64(p, "locationID"))
	return HotplugDevice{
		VendorID:   uint16(propI64(p, "idVendor")),
		ProductID:  uint16(propI64(p, "idProduct")),
		Class:      uint8(propI64(p, "bDeviceClass")),
		BusNum:     int(loc >> 24),
		DevNum:     int(propI64(p, "USB Address")),
		LocationID: loc,
	}
}

func propI64(p map[string]any, key string) int64 {
	if v, ok := p[key].(int64); ok {
		return v
	}
	return 0
}
