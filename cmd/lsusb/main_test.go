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

func TestParseHex(t *testing.T) {
	cases := []struct {
		in      string
		want    uint64
		wantErr bool
	}{
		{"0x1d6b", 0x1d6b, false},
		{"0X1D6B", 0x1d6b, false},
		{"1d6b", 0x1d6b, false},
		{"0x0002", 0x0002, false}, // leading zero digits are kept as digits
		{"0", 0, false},
		{"00", 0, false},
		{"x12", 0, true}, // TrimLeft("0xX") used to accept this as 0x12
		{"0x", 0, true},
		{"", 0, true},
	}
	for _, tc := range cases {
		got, err := parseHex(tc.in, 16, 16)
		if (err != nil) != tc.wantErr {
			t.Errorf("parseHex(%q) err = %v, want error %v", tc.in, err, tc.wantErr)
			continue
		}
		if !tc.wantErr && got != tc.want {
			t.Errorf("parseHex(%q) = %#x, want %#x", tc.in, got, tc.want)
		}
	}
}

func TestDriverWithPorts(t *testing.T) {
	cases := []struct {
		driver   string
		numPorts int
		want     string
	}{
		{"hub", 4, "hub/4p"},
		{"usbhid", 0, "usbhid"},
		{"", 0, "[none]"},
	}
	for _, tc := range cases {
		if got := driverWithPorts(tc.driver, tc.numPorts); got != tc.want {
			t.Errorf("driverWithPorts(%q, %d) = %q, want %q", tc.driver, tc.numPorts, got, tc.want)
		}
	}
}
