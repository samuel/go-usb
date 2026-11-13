package usb

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

func TestHotplugErrorWrapsEPERM(t *testing.T) {
	err := hotplugError(unix.EPERM)
	if !errors.Is(err, ErrHotplugUnsupported) {
		t.Errorf("err = %v, want ErrHotplugUnsupported", err)
	}
	if !errors.Is(err, unix.EPERM) {
		t.Errorf("err = %v, want it to also wrap EPERM", err)
	}
}

func TestHotplugErrorPassesOtherErrors(t *testing.T) {
	other := errors.New("not eperm")
	if err := hotplugError(other); !errors.Is(err, other) || errors.Is(err, ErrHotplugUnsupported) {
		t.Errorf("err = %v, want plain %v (not ErrHotplugUnsupported)", err, other)
	}
}

func deviceAdd() map[string]string {
	return map[string]string{
		"ACTION": "add", "SUBSYSTEM": "usb", "DEVTYPE": "usb_device",
		"PRODUCT": "152d/1561/104", "TYPE": "0/0/0",
		"BUSNUM": "001", "DEVNUM": "003", "DEVNAME": "bus/usb/001/003",
	}
}

func TestUeventToHotplugEvent(t *testing.T) {
	ev, ok := ueventToHotplugEvent(deviceAdd())
	if !ok {
		t.Fatal("expected a usb_device add to map")
	}
	want := HotplugEvent{Type: DeviceArrived, VendorID: 0x152d, ProductID: 0x1561, Class: 0, BusNum: 1, DevNum: 3, Path: "/dev/bus/usb/001/003"}
	if ev != want {
		t.Errorf("event = %+v, want %+v", ev, want)
	}

	// Filtered out: interface-level, non-usb subsystem, and non-add/remove actions.
	iface := deviceAdd()
	iface["DEVTYPE"] = "usb_interface"
	if _, ok := ueventToHotplugEvent(iface); ok {
		t.Error("usb_interface event should be filtered out")
	}
	block := deviceAdd()
	block["SUBSYSTEM"] = "block"
	if _, ok := ueventToHotplugEvent(block); ok {
		t.Error("non-usb subsystem should be filtered out")
	}
	change := deviceAdd()
	change["ACTION"] = "change"
	if _, ok := ueventToHotplugEvent(change); ok {
		t.Error("change action should be filtered out")
	}

	rm := deviceAdd()
	rm["ACTION"] = "remove"
	if ev, _ := ueventToHotplugEvent(rm); ev.Type != DeviceLeft {
		t.Errorf("remove mapped to %v, want left", ev.Type)
	}
}
