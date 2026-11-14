package main

import (
	"bytes"
	"strings"
	"testing"

	"samuelks.com/usb"
)

func TestPrintDescriptor(t *testing.T) {
	desc := &usb.Descriptor{
		Device: &usb.DeviceDescriptor{
			BCDUSB: 0x0320, Class: 0xef, Subclass: 0x02, Protocol: 0x01, MaxPacketSize: 9,
			VendorID: 0x046d, ProductID: 0x08e5, BCDDevice: 0x0021,
			ProductIndex: 2, SerialNumber: 1, NumConfigurations: 1,
		},
		Configurations: []*usb.ConfigurationDescriptor{{
			ConfigurationValue: 1, NumInterfaces: 2, Attributes: 0x80, MaxPower: 250,
			InterfaceAssociations: []*usb.InterfaceAssociationDescriptor{
				{FirstInterface: 0, InterfaceCount: 2, FunctionClass: 0x01, FunctionSubClass: 0x02},
			},
			Interfaces: []*usb.ConfigInterface{{AltSettings: []*usb.InterfaceDescriptor{
				{InterfaceNumber: 1, AlternateSetting: 0, InterfaceClass: 0x01, InterfaceSubclass: 0x02, Extra: make([]byte, 7)},
				{InterfaceNumber: 1, AlternateSetting: 1, InterfaceClass: 0x01, InterfaceSubclass: 0x02, InterfaceIndex: 3, NumEndpoints: 1,
					Endpoints: []*usb.EndpointDescriptor{{
						EndpointAddress: 0x83, Attributes: 0x05, MaxPacketSize: 0x44, Interval: 4,
						Companion: &usb.EndpointCompanionDescriptor{MaxBurst: 1, BytesPerInterval: 68},
					}}},
			}}},
		}},
	}
	var buf bytes.Buffer
	w := &errWriter{w: &buf}
	printDescriptor(w, desc)
	want := `Device descriptor:
  bcdUSB 3.20, class ef/02/01, bMaxPacketSize0 9
  idVendor 0x046d, idProduct 0x08e5, bcdDevice 0.21
  iManufacturer 0, iProduct 2, iSerialNumber 1, 1 configuration(s)
Configuration 1: iConfiguration 0, 2 interface(s), bmAttributes 0x80, bMaxPower 250
  Interface association: interfaces 0-1, function 01/02/00
  Interface 1 alt 0: class 01/02/00, iInterface 0, 0 endpoint(s), 7 bytes class-specific
  Interface 1 alt 1: class 01/02/00, iInterface 3, 1 endpoint(s)
    Endpoint 0x83 IN Isoc, wMaxPacketSize 0x0044, bInterval 4, SuperSpeed bMaxBurst 1 bmAttributes 0x00 wBytesPerInterval 68
`
	if w.err != nil || buf.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", buf.String(), want)
	}
}

func TestPrintBOS(t *testing.T) {
	bos := &usb.BOSDescriptor{DeviceCapabilities: []usb.DeviceCapability{
		{Type: 0x02, USB2Ext: &usb.USB20ExtensionCapability{Attributes: 0x06, LPMSupported: true}},
		{Type: 0x03, SuperSpeed: &usb.SuperSpeedCapability{SpeedsSupported: 0x0e, U1ExitLatency: 10, U2ExitLatency: 1023}},
		{Type: 0x7f, Data: []byte{1, 2}},
	}}
	var buf bytes.Buffer
	w := &errWriter{w: &buf}
	printBOS(w, bos)
	for _, line := range []string{
		"BOS device capabilities:",
		"  USB 2.0 Extension: LPM=true bmAttributes=0x6",
		"  SuperSpeed: speeds=0xe U1exit=10us U2exit=1023us",
		"  Type=0x7f raw=0102",
	} {
		if !strings.Contains(buf.String(), line+"\n") {
			t.Errorf("missing %q in:\n%s", line, buf.String())
		}
	}

	buf.Reset()
	printBOS(w, &usb.BOSDescriptor{})
	if buf.Len() != 0 {
		t.Errorf("empty BOS printed %q", buf.String())
	}
}
