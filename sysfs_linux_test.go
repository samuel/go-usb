package usb

import (
	"context"
	"io/fs"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"
)

// sysfsEnumerateDevices must return an error when the root cannot be opened, not
// terminate the process.
func TestSysfsEnumerateDevicesMissingRootReturnsError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	devs, err := sysfsEnumerateDevices(context.Background(), missing)
	if err == nil {
		t.Fatalf("sysfsEnumerateDevices(%q) = %v, nil; want an error", missing, devs)
	}
}

func TestParseMilliAmps(t *testing.T) {
	tests := []struct {
		in   string
		want int
	}{
		{"100mA", 100},
		{"500mA", 500},
		{"0mA", 0},
		{" 2mA ", 2},
		{"", 0},
		{"mA", 0},
		{"abc", 0},
	}
	for _, tt := range tests {
		if got := parseMilliAmps(tt.in); got != tt.want {
			t.Errorf("parseMilliAmps(%q) = %d, want %d", tt.in, got, tt.want)
		}
	}
}

func TestSysfsNewInterfaceParsesEndpoints(t *testing.T) {
	const p = "devices/1-1:1.0"
	m := fstest.MapFS{
		p + "/bInterfaceNumber":   {Data: []byte("00\n")},
		p + "/bInterfaceClass":    {Data: []byte("03\n")},
		p + "/bInterfaceSubClass": {Data: []byte("01\n")},
		p + "/bInterfaceProtocol": {Data: []byte("02\n")},
		p + "/bNumEndpoints":      {Data: []byte("02\n")},
		p + "/driver":             {Data: []byte("../../../bus/usb/drivers/usbhid"), Mode: fs.ModeSymlink},
		// Endpoints, out of lexical order to exercise the sort.
		p + "/ep_02/bEndpointAddress": {Data: []byte("02\n")},
		p + "/ep_02/bmAttributes":     {Data: []byte("03\n")},
		p + "/ep_02/wMaxPacketSize":   {Data: []byte("0040\n")},
		p + "/ep_02/bInterval":        {Data: []byte("0a\n")},
		p + "/ep_02/type":             {Data: []byte("Interrupt\n")},
		p + "/ep_81/bEndpointAddress": {Data: []byte("81\n")},
		p + "/ep_81/bmAttributes":     {Data: []byte("03\n")},
		p + "/ep_81/wMaxPacketSize":   {Data: []byte("0008\n")},
		p + "/ep_81/bInterval":        {Data: []byte("18\n")},
		p + "/ep_81/type":             {Data: []byte("Interrupt\n")},
	}
	iface, err := sysfsNewInterface(m, p)
	if err != nil {
		t.Fatal(err)
	}
	if iface.Number != 0 || iface.Class != 0x03 || iface.SubClass != 0x01 || iface.Protocol != 0x02 {
		t.Errorf("interface fields = %d/%x:%x:%x, want 0/3:1:2", iface.Number, iface.Class, iface.SubClass, iface.Protocol)
	}
	if iface.Driver != "usbhid" {
		t.Errorf("Driver = %q, want usbhid", iface.Driver)
	}
	if len(iface.Endpoints) != 2 {
		t.Fatalf("got %d endpoints, want 2", len(iface.Endpoints))
	}
	// Sorted by ep_XX name: ep_02 then ep_81.
	if iface.Endpoints[0].Address != 0x02 || iface.Endpoints[0].MaxPacketSize != 0x40 || iface.Endpoints[0].Interval != 0x0a {
		t.Errorf("ep0 = %+v, want addr 0x02 maxpkt 64 interval 10", iface.Endpoints[0])
	}
	if iface.Endpoints[1].Address != 0x81 || iface.Endpoints[1].MaxPacketSize != 8 || iface.Endpoints[1].Type != "Interrupt" {
		t.Errorf("ep1 = %+v, want addr 0x81 maxpkt 8 type Interrupt", iface.Endpoints[1])
	}
}

func TestSysfsFindDevNodesStorageAndSerial(t *testing.T) {
	const p = "devices/2-1:1.0"
	m := fstest.MapFS{
		p + "/bInterfaceNumber":   {Data: []byte("00\n")},
		p + "/bInterfaceClass":    {Data: []byte("08\n")},
		p + "/bInterfaceSubClass": {Data: []byte("06\n")},
		p + "/bInterfaceProtocol": {Data: []byte("50\n")},
		p + "/bNumEndpoints":      {Data: []byte("02\n")},
		p + "/driver":             {Data: []byte("usb-storage"), Mode: fs.ModeSymlink},
		// usb-storage exposes a SCSI host plus a serial node directly.
		p + "/host5/x": {Data: []byte("")},
		p + "/ttyUSB0": {Data: []byte("")},
		p + "/tty/foo": {Data: []byte("")}, // empty namePrefix subdir probe
		"class/scsi_device/5:0:0:0/device/block/sda/x": {Data: []byte("")},
	}
	iface, err := sysfsNewInterface(m, p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(iface.DevNodes, "host5 (sda)") {
		t.Errorf("DevNodes = %v, want it to contain \"host5 (sda)\"", iface.DevNodes)
	}
	if !slices.Contains(iface.DevNodes, "ttyUSB0") {
		t.Errorf("DevNodes = %v, want it to contain \"ttyUSB0\"", iface.DevNodes)
	}
}

func TestSysfsFindHIDNodes(t *testing.T) {
	const p = "devices/3-1:1.0"
	const hid = p + "/0003:046D:C52B.0001"
	m := fstest.MapFS{
		p + "/bInterfaceNumber":   {Data: []byte("00\n")},
		p + "/bInterfaceClass":    {Data: []byte("03\n")},
		p + "/bInterfaceSubClass": {Data: []byte("01\n")},
		p + "/bInterfaceProtocol": {Data: []byte("01\n")},
		p + "/bNumEndpoints":      {Data: []byte("01\n")},
		p + "/driver":             {Data: []byte("usbhid"), Mode: fs.ModeSymlink},
		hid + "/hidraw/hidraw0/x": {Data: []byte("")},
		hid + "/input/input7/x":   {Data: []byte("")},
	}
	iface, err := sysfsNewInterface(m, p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(iface.DevNodes, "hidraw0") || !slices.Contains(iface.DevNodes, "input7") {
		t.Errorf("DevNodes = %v, want hidraw0 and input7", iface.DevNodes)
	}
}

func TestSysfsNewDeviceMaxPowerAndWakeup(t *testing.T) {
	// A single 18-byte device descriptor. The attribute files, not this blob,
	// drive the parsed Device fields, so it only needs to decode cleanly.
	desc := []byte{
		18, 0x01, 0x00, 0x02, 0x09, 0x00, 0x00, 0x40,
		0x6b, 0x1d, 0x02, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	}
	const p = "bus/usb/devices/usb1"
	m := fstest.MapFS{
		p + "/descriptors":     {Data: desc},
		p + "/bDeviceClass":    {Data: []byte("09\n")},
		p + "/bDeviceSubClass": {Data: []byte("00\n")},
		p + "/bDeviceProtocol": {Data: []byte("00\n")},
		p + "/idVendor":        {Data: []byte("1d6b\n")},
		p + "/idProduct":       {Data: []byte("0002\n")},
		p + "/version":         {Data: []byte(" 2.00\n")},
		p + "/speed":           {Data: []byte("480\n")},
		p + "/bMaxPower":       {Data: []byte("100mA\n")},
		p + "/maxchild":        {Data: []byte("4\n")},
		p + "/power/wakeup":    {Data: []byte("enabled\n")},
	}
	d, err := sysfsNewDevice(m, p)
	if err != nil {
		t.Fatal(err)
	}
	if d.MaxPower != "100mA" || d.MaxPowerMilliAmps != 100 {
		t.Errorf("MaxPower=%q MaxPowerMilliAmps=%d, want 100mA/100", d.MaxPower, d.MaxPowerMilliAmps)
	}
	if d.Wakeup != "enabled" {
		t.Errorf("Wakeup = %q, want enabled", d.Wakeup)
	}
	if d.USBVersion != "2.00" {
		t.Errorf("USBVersion = %q, want 2.00", d.USBVersion)
	}
}

// TestSysfsObjectKernelFormatting pins the parsing of attributes as the kernel
// formats them in drivers/usb/core/sysfs.c: hex with no prefix, space padding,
// and a trailing newline that must not be stripped from binary attributes.
func TestSysfsObjectKernelFormatting(t *testing.T) {
	m := fstest.MapFS{
		"d/bNumEndpoints":     {Data: []byte("0a\n")}, // %02x
		"d/bNumInterfaces":    {Data: []byte(" 1\n")}, // %2d
		"d/bmAttributes":      {Data: []byte("e0\n")}, // %2x
		"d/bAlternateSetting": {Data: []byte(" 3\n")}, // %2d
		"d/descriptors":       {Data: []byte{0x07, 0x0a}},
		"d/product":           {Data: []byte("Widget \n")},
	}
	so := sysfsObject{fs: m, basePath: "d"}
	ints := []struct {
		name string
		base int
		want int64
	}{
		{"bNumEndpoints", 16, 10},
		{"bNumInterfaces", 10, 1},
		{"bmAttributes", 16, 0xe0},
		{"bAlternateSetting", 10, 3},
	}
	for _, tt := range ints {
		got, err := so.readInt64(tt.name, tt.base)
		if err != nil || got != tt.want {
			t.Errorf("readInt64(%s) = %d, %v; want %d", tt.name, got, err, tt.want)
		}
	}
	raw, err := so.readAttr("descriptors")
	if err != nil || !slices.Equal(raw, []byte{0x07, 0x0a}) {
		t.Errorf("readAttr(descriptors) = % x, %v; want 07 0a", raw, err)
	}
	if s, err := so.readString("product"); err != nil || s != "Widget " {
		t.Errorf("readString(product) = %q, %v; want \"Widget \"", s, err)
	}
}

// bNumEndpoints is printed as %02x, so counts of 10 and up are hex digits.
func TestSysfsNewInterfaceHexEndpointCount(t *testing.T) {
	const p = "devices/1-1:1.0"
	m := fstest.MapFS{
		p + "/bInterfaceNumber":   {Data: []byte("00\n")},
		p + "/bInterfaceClass":    {Data: []byte("ff\n")},
		p + "/bInterfaceSubClass": {Data: []byte("00\n")},
		p + "/bInterfaceProtocol": {Data: []byte("00\n")},
		p + "/bNumEndpoints":      {Data: []byte("0f\n")},
	}
	iface, err := sysfsNewInterface(m, p)
	if err != nil {
		t.Fatal(err)
	}
	if iface.NumEndpoints != 15 {
		t.Errorf("NumEndpoints = %d, want 15", iface.NumEndpoints)
	}
}

// A device whose descriptors do not decode is kept with a nil Descriptor, so a
// hub with a bad blob does not hide the devices behind it.
func TestSysfsNewDeviceMalformedDescriptorKept(t *testing.T) {
	devDesc := []byte{
		18, 0x01, 0x00, 0x02, 0x09, 0x00, 0x00, 0x40,
		0x6b, 0x1d, 0x02, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	}
	// An interface descriptor before any configuration is rejected.
	bad := append(slices.Clone(devDesc), 9, 0x04, 0x00, 0x00, 0x01, 0x03, 0x01, 0x01, 0x00)
	attrs := func(m fstest.MapFS, p string, desc []byte) {
		m[p+"/descriptors"] = &fstest.MapFile{Data: desc}
		for k, v := range map[string]string{
			"bDeviceClass": "09", "bDeviceSubClass": "00", "bDeviceProtocol": "00",
			"idVendor": "1d6b", "idProduct": "0002", "version": " 2.00", "speed": "480",
			"bMaxPower": "0mA", "maxchild": "4",
		} {
			m[p+"/"+k] = &fstest.MapFile{Data: []byte(v + "\n")}
		}
	}
	const hub = "bus/usb/devices/usb1"
	m := fstest.MapFS{}
	attrs(m, hub, bad)
	attrs(m, hub+"/1-1", devDesc)
	d, err := sysfsNewDevice(m, hub)
	if err != nil {
		t.Fatal(err)
	}
	if d.Descriptor != nil {
		t.Errorf("Descriptor = %+v, want nil", d.Descriptor)
	}
	if d.VendorID != 0x1d6b {
		t.Errorf("VendorID = %04x, want 1d6b", d.VendorID)
	}
	if len(d.Children) != 1 || d.Children[0].Descriptor == nil {
		t.Errorf("Children = %+v, want one child with a decoded descriptor", d.Children)
	}
}
