package iokit

import (
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/ebitengine/purego"
	ioreg "samuelks.com/iokit"
	"samuelks.com/usb/internal/usberr"
)

// captureEntitlement lets a process capture USB devices from their kernel
// drivers without running as root.
const captureEntitlement = "com.apple.vm.device-access"

// kIOServiceInteractionAllowed lets IOServiceAuthorize prompt the user.
const kIOServiceInteractionAllowed = 1

var (
	ioServiceAuthorize func(service uint32, options uint32) int32

	secTaskCreateFromSelf          func(alloc uintptr) uintptr
	secTaskCopyValueForEntitlement func(task, entitlement uintptr, err *uintptr) uintptr

	entitledOnce sync.Once
	entitled     bool
)

// registerCapture binds the functions capture uses. Security.framework is
// optional: without it no process counts as entitled.
func registerCapture(io uintptr) {
	purego.RegisterLibFunc(&ioServiceAuthorize, io, "IOServiceAuthorize")
	sec, err := purego.Dlopen("/System/Library/Frameworks/Security.framework/Security", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		return
	}
	purego.RegisterLibFunc(&secTaskCreateFromSelf, sec, "SecTaskCreateFromSelf")
	purego.RegisterLibFunc(&secTaskCopyValueForEntitlement, sec, "SecTaskCopyValueForEntitlement")
}

// CaptureAllowed reports whether the process may capture a device from its
// kernel drivers: it runs as root or holds the com.apple.vm.device-access
// entitlement. IOKit does not report the lack of either; the capture
// silently does nothing.
func CaptureAllowed() bool {
	if os.Geteuid() == 0 {
		return true
	}
	if load() != nil {
		return false
	}
	entitledOnce.Do(func() {
		if secTaskCreateFromSelf == nil {
			return
		}
		task := secTaskCreateFromSelf(kCFAllocatorDefault)
		if task == 0 {
			return
		}
		defer ioreg.CFRelease(task)
		key := ioreg.CFString(captureEntitlement)
		defer ioreg.CFRelease(key)
		v := secTaskCopyValueForEntitlement(task, key, nil)
		if v == 0 {
			return
		}
		defer ioreg.CFRelease(v)
		b, _ := ioreg.GoValue(v)
		entitled, _ = b.(bool)
	})
	return entitled
}

// authorize asks IOKit to authorize the device for this process, which an
// entitled process needs before it can capture the device.
func (d *Device) authorize() error {
	svc := findServiceByLocationID(d.loc)
	if svc == 0 {
		return fmt.Errorf("iokit: no USB device with locationID %#x: %w", d.loc, usberr.ErrNoDevice)
	}
	defer svc.Release()
	if kr := ioServiceAuthorize(uint32(svc), kIOServiceInteractionAllowed); kr != kernSuccess {
		return fmt.Errorf("iokit: IOServiceAuthorize failed: %w", ioReturnError(kr))
	}
	return nil
}

// registryEntryID returns entry's registry entry ID, or 0.
func registryEntryID(entry ioreg.Object) uint64 {
	id, _ := entry.EntryID()
	return id
}

// AwaitReEnumerated waits up to timeout for the device at locationID to
// return from re-enumeration: present under a registry entry ID other than
// oldID.
func AwaitReEnumerated(locationID uint32, oldID uint64, timeout time.Duration) error {
	if err := load(); err != nil {
		return err
	}
	deadline := time.Now().Add(timeout)
	for {
		if svc := findServiceByLocationID(locationID); svc != 0 {
			id := registryEntryID(svc)
			svc.Release()
			if id != oldID {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("iokit: device %#x did not re-enumerate within %v: %w", locationID, timeout, usberr.ErrTimeout)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
