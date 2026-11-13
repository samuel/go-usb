package main

import (
	"bytes"
	"testing"

	"samuelks.com/usb"
)

func TestTreeDevices(t *testing.T) {
	// A hand-built topology mirroring a real machine: bus 1 root hub with a
	// downstream hub (a 2-interface HID behind it) and a UAS mass-storage device,
	// plus a SuperSpeed bus 2 root hub. ids is nil so class names come from the
	// built-in fallback (hermetic, no usb.ids dependency).
	hid := &usb.Device{
		BusNum: 1, Port: 1, DevNum: 4, Speed: "1.5",
		Interfaces: []*usb.Interface{
			{Number: 0, Class: 0x03, Driver: "usbhid"},
			{Number: 1, Class: 0x03, Driver: "usbhid"},
		},
	}
	hub := &usb.Device{
		BusNum: 1, Port: 7, DevNum: 2, NumPorts: 4, Speed: "480",
		Interfaces: []*usb.Interface{{Number: 0, Class: 0x09, Driver: "hub"}},
		Children:   []*usb.Device{hid},
	}
	storage := &usb.Device{
		BusNum: 1, Port: 13, DevNum: 3, Speed: "480",
		Interfaces: []*usb.Interface{{Number: 0, Class: 0x08, Driver: "uas"}},
	}
	root1 := &usb.Device{
		BusNum: 1, Port: 1, DevNum: 1, NumPorts: 16, Speed: "480",
		HostControllerDriver: "xhci_hcd",
		// Children intentionally out of port order to exercise sorting.
		Children: []*usb.Device{storage, hub},
	}
	root2 := &usb.Device{
		BusNum: 2, Port: 1, DevNum: 1, NumPorts: 10, Speed: "5000",
		HostControllerDriver: "xhci_hcd",
	}

	want := `/:  Bus 001.Port 001: Dev 001, Class=root_hub, Driver=xhci_hcd/16p, 480M
    |__ Port 007: Dev 002, If 0, Class=Hub, Driver=hub/4p, 480M
        |__ Port 001: Dev 004, If 0, Class=Human Interface Device, Driver=usbhid, 1.5M
        |__ Port 001: Dev 004, If 1, Class=Human Interface Device, Driver=usbhid, 1.5M
    |__ Port 013: Dev 003, If 0, Class=Mass Storage, Driver=uas, 480M
/:  Bus 002.Port 001: Dev 001, Class=root_hub, Driver=xhci_hcd/10p, 5000M
`

	var buf bytes.Buffer
	treeDevices(&buf, []*usb.Device{root2, root1}, nil)
	if got := buf.String(); got != want {
		t.Errorf("tree output mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}
