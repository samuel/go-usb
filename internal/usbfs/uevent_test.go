//go:build linux

package usbfs

import "testing"

func TestParseUevent(t *testing.T) {
	// A representative kernel uevent: "ACTION@DEVPATH" header, NUL-separated
	// KEY=VALUE entries, an empty value, and a trailing NUL.
	payload := []byte("add@/devices/pci0000:00/usb1/1-2\x00" +
		"ACTION=add\x00SUBSYSTEM=usb\x00DEVNAME=bus/usb/001/003\x00" +
		"DEVTYPE=usb_device\x00PRODUCT=152d/1561/104\x00TYPE=0/0/0\x00" +
		"BUSNUM=001\x00DEVNUM=003\x00EMPTY=\x00")

	m := parseUevent(payload)

	want := map[string]string{
		"ACTION": "add", "SUBSYSTEM": "usb", "DEVNAME": "bus/usb/001/003",
		"DEVTYPE": "usb_device", "PRODUCT": "152d/1561/104", "TYPE": "0/0/0",
		"BUSNUM": "001", "DEVNUM": "003", "EMPTY": "",
	}
	for k, v := range want {
		if got, ok := m[k]; !ok || got != v {
			t.Errorf("m[%q] = %q (ok=%v), want %q", k, got, ok, v)
		}
	}
	// The "add@/devices/..." header has no '=' and must not become a key.
	for k := range m {
		if k == "add@/devices/pci0000:00/usb1/1-2" {
			t.Error("header token was parsed as a key")
		}
	}
	if len(m) != len(want) {
		t.Errorf("parsed %d keys, want %d: %v", len(m), len(want), m)
	}
}
