package main

import (
	"strings"
	"testing"

	"samuelks.com/usb"
	"samuelks.com/usb/usbids"
)

const sampleIDs = `1d6b  Linux Foundation
	0002  2.0 root hub
C 03  Human Interface Device
	01  Boot Interface Subclass
		01  Keyboard
C 09  Hub
`

func TestDescribeDevices(t *testing.T) {
	ids, err := usbids.ParseIDs(strings.NewReader(sampleIDs))
	if err != nil {
		t.Fatal(err)
	}

	kbd := &usb.Device{
		Class: 0x00, VendorID: 0x046d, ProductID: 0xc52b,
		Manufacturer: "Logitech", Product: "Receiver",
		USBVersion: "2.00", Speed: "12", MaxPower: "98mA", MaxPowerMilliAmps: 98,
		Wakeup: "enabled", BusNum: 1, DevNum: 4, Port: 1,
		Interfaces: []*usb.Interface{
			{
				Number: 0, Class: 0x03, SubClass: 0x01, Protocol: 0x01,
				NumEndpoints: 1, Driver: "usbhid", DevNodes: []string{"hidraw0", "input7"},
				Endpoints: []*usb.Endpoint{
					{Address: 0x81, Attributes: 0x03, MaxPacketSize: 8, Interval: 24, Type: "Interrupt"},
				},
			},
		},
	}
	root := &usb.Device{
		Class: classHub, VendorID: 0x1d6b, ProductID: 0x0002,
		USBVersion: "2.00", Speed: "480", BusNum: 1, DevNum: 1, Port: 1,
		Children: []*usb.Device{kbd},
	}

	var sb strings.Builder
	if err := describeDevices(&sb, []*usb.Device{root}, ids, nil); err != nil {
		t.Fatal(err)
	}
	out := sb.String()

	wantSubstrings := []string{
		"Bus 001 Device 001 Port 1: ID 1d6b:0002 Linux Foundation 2.0 root hub (hub)",
		"Class 09 (Hub), USB 2.00, 480 Mbps, -", // root hub: no bMaxPower → dash
		"Bus 001 Device 004 Port 1: ID 046d:c52b Logitech Receiver",
		"USB 2.00, 12 Mbps, 98mA, wakeup enabled",
		"Interface 0: 03:01:01 (Keyboard), 1 endpoint(s), driver usbhid, nodes [hidraw0 input7]",
		"Endpoint 0x81 IN Interrupt, maxpkt 8, interval 24",
	}
	for _, want := range wantSubstrings {
		if !strings.Contains(out, want) {
			t.Errorf("describeDevices output missing %q\n--- full output ---\n%s", want, out)
		}
	}
}

func TestEndpointHelpers(t *testing.T) {
	if endpointDir(0x81) != "IN" || endpointDir(0x02) != "OUT" {
		t.Errorf("endpointDir wrong: %q %q", endpointDir(0x81), endpointDir(0x02))
	}
	types := map[byte]string{0x00: "Control", 0x01: "Isoc", 0x02: "Bulk", 0x03: "Interrupt"}
	for attr, want := range types {
		if got := endpointTypeName(attr); got != want {
			t.Errorf("endpointTypeName(%#x) = %q, want %q", attr, got, want)
		}
	}
	if nameSuffix("") != "" || nameSuffix("Hub") != " (Hub)" {
		t.Errorf("nameSuffix wrong")
	}
	if orDash("") != "-" || orDash("x") != "x" {
		t.Errorf("orDash wrong")
	}
}
