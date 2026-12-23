package usb

import (
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"

	"samuelks.com/usb/internal/ugen"
)

func unhex(s string) []byte {
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		panic(err)
	}
	return b
}

func setString(dst []byte, s string) { copy(dst, s) }

// The fixtures below are what the kernel reported for QEMU's emulated devices.

func rootHubNode() *ugenNode {
	n := &ugenNode{
		path:       "/dev/ugen0.1",
		info:       ugen.DeviceInfo{Addr: 1, Index: 1, Class: 9, Protocol: 3, ConfigNo: 1, Speed: ugen.SpeedSuper},
		device:     unhex("12 01 00 03 09 00 03 09 00 00 00 00 00 01 01 02 00 01"),
		configs:    [][]byte{unhex("09 02 1f 00 01 01 00 40 00 09 04 00 00 01 09 00 00 00 07 05 81 03 02 00 ff 06 30 00 00 00 00")},
		interfaces: []ugenInterface{{driver: "uhub0"}},
		numPorts:   8,
		controller: "xhci0",
	}
	setString(n.info.Vendor[:], "(0x1b36)")
	setString(n.info.Product[:], "XHCI root HUB")
	return n
}

func storageNode() *ugenNode {
	n := &ugenNode{
		path:   "/dev/ugen0.2",
		info:   ugen.DeviceInfo{VendorNo: 0x46f4, ProductNo: 1, Addr: 1, Index: 2, ConfigNo: 1, Speed: ugen.SpeedSuper, HubIndex: 1, HubPort: 1},
		device: unhex("12 01 00 03 00 00 00 09 f4 46 01 00 00 00 01 02 03 01"),
		configs: [][]byte{unhex("09 02 2c 00 01 01 06 c0 00 09 04 00 00 02 08 06 50 00 07 05 81 02 00 04 00 06 30 0f 00 00 00 " +
			"07 05 02 02 00 04 00 06 30 0f 00 00 00")},
		interfaces: []ugenInterface{{driver: "umass0"}},
	}
	setString(n.info.Vendor[:], "QEMU")
	setString(n.info.Product[:], "QEMU USB HARDDRIVE")
	setString(n.info.Serial[:], "1-0000:00:02.0-2")
	return n
}

func audioNode() *ugenNode {
	n := &ugenNode{
		path:   "/dev/ugen0.4",
		info:   ugen.DeviceInfo{VendorNo: 0x46f4, ProductNo: 2, Addr: 3, Index: 4, ConfigNo: 1, Speed: ugen.SpeedFull, HubIndex: 5, HubPort: 3},
		device: unhex("12 01 00 01 00 00 00 40 f4 46 02 00 00 00 01 02 03 01"),
		configs: [][]byte{unhex("09 02 71 00 02 01 04 c0 32 09 04 00 00 00 01 01 00 05 09 24 01 00 01 2b 00 01 01 " +
			"0c 24 02 01 01 01 00 02 03 00 00 06 0d 24 06 02 01 02 01 00 02 00 02 00 07 09 24 03 03 01 03 00 02 08 " +
			"09 04 01 00 00 01 02 00 09 09 04 01 01 01 01 02 00 0a 07 24 01 01 00 01 00 0b 24 02 01 02 02 10 01 80 bb 00 " +
			"09 05 01 0d c0 00 01 00 00 07 25 01 00 00 00 00")},
		interfaces: []ugenInterface{{driver: "uaudio0", devNodes: []string{"dsp0"}}, {altIndex: 1}},
	}
	setString(n.info.Vendor[:], "QEMU")
	setString(n.info.Product[:], "QEMU USB Audio")
	return n
}

func TestBuildDevices(t *testing.T) {
	hub := &ugenNode{
		path:       "/dev/ugen0.5",
		info:       ugen.DeviceInfo{VendorNo: 0x0409, ProductNo: 0x55aa, Index: 5, Class: 9, ConfigNo: 1, Speed: ugen.SpeedFull, HubIndex: 1, HubPort: 4},
		device:     unhex("12 01 10 01 09 00 00 08 09 04 aa 55 01 01 00 00 00 01"),
		configs:    [][]byte{unhex("09 02 19 00 01 01 00 e0 00 09 04 00 00 01 09 00 00 00 07 05 81 03 02 00 ff")},
		interfaces: []ugenInterface{{driver: "uhub1"}},
		numPorts:   8,
	}
	setString(hub.info.Vendor[:], "vendor 0x0409")
	setString(hub.info.Product[:], "product 0x55aa")

	// The audio device comes before the hub it is behind.
	roots := buildDevices([]*ugenNode{rootHubNode(), storageNode(), audioNode(), hub})
	if len(roots) != 1 {
		t.Fatalf("roots = %d, want 1", len(roots))
	}
	root := roots[0]
	if root.Port != 1 || root.NumPorts != 8 || root.HostControllerDriver != "xhci0" || root.Speed != "5000" ||
		root.Class != classHub || root.USBVersion != "3.00" || root.Product != "XHCI root HUB" {
		t.Errorf("root hub = %+v", root)
	}
	if len(root.Children) != 2 {
		t.Fatalf("root hub children = %d, want 2", len(root.Children))
	}

	disk := root.Children[0]
	if disk.VendorID != 0x46f4 || disk.BusNum != 0 || disk.DevNum != 2 || disk.Port != 1 || disk.DevPath != "/dev/ugen0.2" ||
		disk.Manufacturer != "QEMU" || disk.Serial != "1-0000:00:02.0-2" {
		t.Errorf("storage = %+v", disk)
	}
	in := disk.Interfaces[0]
	if in.Driver != "umass0" || in.Class != 8 || in.SubClass != 6 || in.Protocol != 0x50 || in.NumEndpoints != 2 {
		t.Errorf("storage interface = %+v", in)
	}
	if ep := in.Endpoints[1]; ep.Address != 0x02 || ep.Type != "Bulk" || ep.MaxPacketSize != 1024 {
		t.Errorf("storage endpoint = %+v", ep)
	}

	h := root.Children[1]
	if h.Manufacturer != "" || h.Product != "" {
		t.Errorf("hub without strings = %q %q, want the kernel's placeholders dropped", h.Manufacturer, h.Product)
	}
	if len(h.Children) != 1 {
		t.Fatalf("hub children = %d, want 1", len(h.Children))
	}
	audio := h.Children[0]
	if audio.MaxPowerMilliAmps != 100 || audio.MaxPower != "100mA" || audio.NumInterfaces != 2 || audio.Speed != "12" {
		t.Errorf("audio = %+v", audio)
	}
	if nodes := audio.Interfaces[0].DevNodes; !slices.Equal(nodes, []string{"dsp0"}) {
		t.Errorf("audio DevNodes = %v", nodes)
	}
	if in := audio.Interfaces[1]; in.Driver != "" || len(in.Endpoints) != 1 || in.Endpoints[0].Type != "Isoc" {
		t.Errorf("audio streaming interface = %+v, want its current alternate setting", in)
	}
}

func TestBuildDevicesIncomplete(t *testing.T) {
	orphan := storageNode() // its hub went away between the listing and the query
	orphan.info.HubIndex = 9
	unconfigured := storageNode()
	unconfigured.info.Index, unconfigured.info.ConfigNo, unconfigured.interfaces = 3, 0, nil
	garbled := storageNode()
	garbled.info.Index, garbled.device = 4, []byte{1}
	roots := buildDevices([]*ugenNode{orphan, rootHubNode(), unconfigured, garbled})
	if len(roots) != 2 || roots[0].DevNum != 2 {
		t.Fatalf("roots = %+v, want the orphan and the root hub", roots)
	}
	ds := roots[1].Children
	if len(ds) != 2 || ds[0].Descriptor == nil || len(ds[0].Interfaces) != 0 || ds[0].MaxPower != "" {
		t.Errorf("unconfigured device = %+v", ds[0])
	}
	if ds[1].Descriptor != nil || ds[1].VendorID != 0x46f4 {
		t.Errorf("device with bad descriptors = %+v", ds[1])
	}
}

func TestHubNumPorts(t *testing.T) {
	for speed, want := range map[uint8]uint16{ugen.SpeedHigh: 0x2900, ugen.SpeedSuper: 0x2a00} {
		n, err := hubNumPorts(func(_, _ byte, value, _ uint16, data []byte) (int, error) {
			if value != want {
				t.Errorf("speed %d: wValue = %#x, want %#x", speed, value, want)
			}
			return copy(data, []byte{9, 0x29, 4}), nil
		}, speed)
		if n != 4 || err != nil {
			t.Errorf("hubNumPorts = (%d, %v)", n, err)
		}
	}
	if _, err := hubNumPorts(func(_, _ byte, _, _ uint16, _ []byte) (int, error) { return 2, nil }, ugen.SpeedHigh); err == nil {
		t.Error("no error for a short descriptor")
	}
	fail := errors.New("fail")
	if _, err := hubNumPorts(func(_, _ byte, _, _ uint16, _ []byte) (int, error) { return 0, fail }, ugen.SpeedHigh); !errors.Is(err, fail) {
		t.Errorf("err = %v", err)
	}
}
