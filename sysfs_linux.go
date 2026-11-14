package usb

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

const sysfsRootPath = "/sys"

// parseMilliAmps parses a bMaxPower value such as "100mA" into milliamps,
// returning 0 when there is no leading integer.
func parseMilliAmps(s string) int {
	s = strings.TrimSpace(s)
	end := 0
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	v, _ := strconv.Atoi(s[:end])
	return v
}

// parsePort derives the port number from a sysfs node name. Root hubs, named
// "usbN", report port 1; other names are "B-P" or "B-P.P...", whose last dotted
// component is the port.
func parsePort(name string) int {
	if strings.HasPrefix(name, "usb") {
		return 1
	}
	if i := strings.IndexByte(name, '-'); i >= 0 {
		name = name[i+1:]
	}
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		name = name[i+1:]
	}
	port, _ := strconv.Atoi(name)
	return port
}

// resolveControllerDriver returns the driver of a root hub's host controller,
// which is the parent of the root hub's node in the real device tree.
func resolveControllerDriver(fsys fs.FS, devPath string) (string, error) {
	target, err := fs.ReadLink(fsys, devPath)
	if err != nil {
		return "", err
	}
	realPath := filepath.Clean(filepath.Join(filepath.Dir(devPath), target))
	driver, err := fs.ReadLink(fsys, filepath.Join(filepath.Dir(realPath), "driver"))
	if err != nil {
		return "", err
	}
	return filepath.Base(driver), nil
}

func sysfsNewDevice(sysfs fs.FS, path string) (*Device, error) {
	d := &Device{}
	so := sysfsObject{fs: sysfs, basePath: path}

	descBytes, err := so.readAttr("descriptors")
	if err != nil {
		return nil, err
	}
	// A malformed descriptor leaves Descriptor nil rather than dropping the
	// device, which for a hub would also drop everything behind it.
	if d.Descriptor, err = DecodeDescriptor(bytes.NewReader(descBytes)); err != nil {
		slog.Warn("usb: malformed descriptors", "path", path, "err", err)
		d.Descriptor = nil
	}

	d.Class, err = coerceIntWithError[DeviceClass](so.readInt64("bDeviceClass", 16))
	if err != nil {
		return nil, err
	}
	d.SubClass, err = so.readInt64("bDeviceSubClass", 16)
	if err != nil {
		return nil, err
	}
	d.Protocol, err = so.readInt64("bDeviceProtocol", 16)
	if err != nil {
		return nil, err
	}
	d.VendorID, err = coerceIntWithError[uint16](so.readInt64("idVendor", 16))
	if err != nil {
		return nil, err
	}
	d.ProductID, err = coerceIntWithError[uint16](so.readInt64("idProduct", 16))
	if err != nil {
		return nil, err
	}
	// The product and manufacturer may not exist, so ignore those errors.
	d.Manufacturer, _ = so.readString("manufacturer")
	d.Product, _ = so.readString("product")
	/*
		name = manufacturer + " " + product
		if self.name:
			mch = re.match(r"Linux [^ ]* (.hci[_-]hcd) .HCI Host Controller", self.name)
			if mch:
				self.name = mch.group(1)
		if not self.name:
			self.name = find_usb_prod(self.vid, self.pid)
		# Some USB Card readers have a better name then Generic ...
		if self.name.startswith("Generic"):
			oldnm = self.name
			self.name = find_usb_prod(self.vid, self.pid)
			if not self.name:
				self.name = oldnm
	*/
	d.Serial, _ = so.readString("serial")

	d.USBVersion, err = so.readString("version")
	if err != nil {
		return nil, err
	}
	d.USBVersion = strings.TrimSpace(d.USBVersion)
	d.Speed, err = so.readString("speed")
	if err != nil {
		return nil, err
	}
	d.MaxPower, err = so.readString("bMaxPower")
	if err != nil {
		return nil, err
	}
	d.MaxPowerMilliAmps = parseMilliAmps(d.MaxPower)
	d.NumPorts, err = coerceIntWithError[int](so.readInt64("maxchild", 10))
	if err != nil {
		return nil, err
	}
	d.NumInterfaces, _ = coerceIntWithError[int](so.readInt64("bNumInterfaces", 10))
	d.BusNum, _ = coerceIntWithError[int](so.readInt64("busnum", 10))
	d.DevNum, _ = coerceIntWithError[int](so.readInt64("devnum", 10))
	// usbfs nodes are named /dev/bus/usb/BBB/DDD after busnum and devnum.
	if d.BusNum > 0 && d.DevNum > 0 {
		d.DevPath = fmt.Sprintf("/dev/bus/usb/%03d/%03d", d.BusNum, d.DevNum)
	}

	nodeName := filepath.Base(path)
	d.Port = parsePort(nodeName)
	// Root hubs report the host controller's driver.
	if strings.HasPrefix(nodeName, "usb") {
		d.HostControllerDriver, _ = resolveControllerDriver(sysfs, path)
	}
	// power/wakeup is absent unless the device supports remote wakeup.
	d.Wakeup, _ = so.readString("power/wakeup")

	paths, err := fs.Glob(sysfs, filepath.Join(path, "*"))
	if err != nil {
		return nil, err
	}
	for _, p := range paths {
		name := filepath.Base(p)
		if name == "" || !unicode.IsDigit(rune(name[0])) {
			continue
		}
		// A bad entry, such as a device unplugged mid-walk, is logged and
		// skipped so the rest of the tree is still returned.
		isInterface, err := fileExists(sysfs, filepath.Join(p, "bInterfaceClass"))
		if err != nil {
			slog.Warn("usb: skipping sysfs entry", "path", p, "err", err)
			continue
		}
		if isInterface {
			iface, err := sysfsNewInterface(sysfs, p)
			if err != nil {
				slog.Warn("usb: skipping interface", "path", p, "err", err)
				continue
			}
			d.Interfaces = append(d.Interfaces, iface)
		} else {
			child, err := sysfsNewDevice(sysfs, p)
			if err != nil {
				slog.Warn("usb: skipping device", "path", p, "err", err)
				continue
			}
			d.Children = append(d.Children, child)
		}
	}

	return d, nil
}

func sysfsNewEndpoint(sysfs fs.FS, path string) (*Endpoint, error) {
	ep := &Endpoint{}
	so := sysfsObject{fs: sysfs, basePath: path}
	var err error
	if ep.Address, err = coerceIntWithError[byte](so.readInt64("bEndpointAddress", 16)); err != nil {
		return nil, err
	}
	if ep.Attributes, err = coerceIntWithError[byte](so.readInt64("bmAttributes", 16)); err != nil {
		return nil, err
	}
	if ep.MaxPacketSize, err = coerceIntWithError[uint16](so.readInt64("wMaxPacketSize", 16)); err != nil {
		return nil, err
	}
	if ep.Interval, err = coerceIntWithError[byte](so.readInt64("bInterval", 16)); err != nil {
		return nil, err
	}
	// "type" is derived from bmAttributes and is absent on very old kernels.
	ep.Type, _ = so.readString("type")
	return ep, nil
}

func sysfsNewInterface(sysfs fs.FS, path string) (*Interface, error) {
	iface := &Interface{}
	so := sysfsObject{fs: sysfs, basePath: path}
	var err error
	iface.Number, err = coerceIntWithError[int](so.readInt64("bInterfaceNumber", 16))
	if err != nil {
		return nil, err
	}
	iface.Class, err = coerceIntWithError[InterfaceClass](so.readInt64("bInterfaceClass", 16))
	if err != nil {
		return nil, err
	}
	iface.SubClass, err = so.readInt64("bInterfaceSubClass", 16)
	if err != nil {
		return nil, err
	}
	iface.Protocol, err = so.readInt64("bInterfaceProtocol", 16)
	if err != nil {
		return nil, err
	}
	iface.NumEndpoints, err = coerceIntWithError[int](so.readInt64("bNumEndpoints", 16))
	if err != nil {
		return nil, err
	}
	// The driver symlink is absent when no driver is bound.
	iface.Driver, _ = so.readLink("driver")

	// Endpoints live in ep_XX subdirectories of the interface.
	epPaths, err := fs.Glob(sysfs, filepath.Join(path, "ep_*"))
	if err != nil {
		return nil, err
	}
	slices.Sort(epPaths)
	for _, ep := range epPaths {
		endpoint, err := sysfsNewEndpoint(sysfs, ep)
		if err != nil {
			return nil, err
		}
		iface.Endpoints = append(iface.Endpoints, endpoint)
	}

	// Device nodes the bound driver exposes.
	iface.DevNodes = findDevNodes(sysfs, path, iface.Driver)
	return iface, nil
}

// devNodeSpec describes one probe: scan subdir of the interface directory, or
// the interface directory itself when empty, for entries whose name begins with
// namePrefix, and report each as display+name.
type devNodeSpec struct {
	subdir     string
	namePrefix string
	display    string
	storage    bool // also expand host entries to their SCSI block devices
}

// devNodeSpecs are the kernel subsystems whose nodes a bound USB driver may
// create for an interface, in report order.
var devNodeSpecs = []devNodeSpec{
	{subdir: "", namePrefix: "host", display: "", storage: true}, // usb-storage
	{subdir: "video4linux", namePrefix: "video", display: "video4linux/"},
	{subdir: "sound", namePrefix: "card", display: "sound/"},
	{subdir: "net", namePrefix: "", display: "net/"},
	{subdir: "input", namePrefix: "input", display: "input/"},
	{subdir: "", namePrefix: "usb:hiddev", display: ""},
	{subdir: "bluetooth", namePrefix: "hci", display: "bluetooth/"},
	{subdir: "", namePrefix: "ttyUSB", display: ""},
	{subdir: "tty", namePrefix: "", display: "tty/"},
	{subdir: "", namePrefix: "usb:lp", display: ""},
	{subdir: "usb", namePrefix: "", display: "usb/"},
}

// hidDirRE matches a HID device subdirectory such as "0003:046D:C52B.0001".
var hidDirRE = regexp.MustCompile(`^[0-9A-Fa-f]{4}:[0-9A-Fa-f]{4}:[0-9A-Fa-f]{4}\.[0-9A-Fa-f]{4}$`)

// findDevNodes resolves the device nodes a bound driver exposes for the
// interface at ifacePath, which is relative to the sysfs root. It probes the
// well-known subsystem subdirectories, expands usb-storage SCSI hosts to their
// block devices, and digs into per-HID directories for hidraw and input nodes.
func findDevNodes(fsys fs.FS, ifacePath, driver string) []string {
	var nodes []string
	for _, spec := range devNodeSpecs {
		dir := ifacePath
		if spec.subdir != "" {
			dir = filepath.Join(ifacePath, spec.subdir)
		}
		entries, err := fs.ReadDir(fsys, dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if !strings.HasPrefix(name, spec.namePrefix) {
				continue
			}
			node := spec.display + name
			if spec.storage {
				if blocks := findStorageBlocks(fsys, strings.TrimPrefix(name, "host")); blocks != "" {
					node += " (" + blocks + ")"
				}
			}
			nodes = append(nodes, node)
		}
	}
	if driver == "usbhid" {
		nodes = append(nodes, findHIDNodes(fsys, ifacePath)...)
	}
	return nodes
}

// findStorageBlocks returns the block device names, such as "sda", attached to a
// SCSI host number.
func findStorageBlocks(fsys fs.FS, hostNo string) string {
	entries, err := fs.ReadDir(fsys, "class/scsi_device")
	if err != nil {
		return ""
	}
	var blocks []string
	for _, e := range entries {
		// scsi_device entries are named "H:B:T:L"; match the host component.
		host, _, ok := strings.Cut(e.Name(), ":")
		if !ok || host != hostNo {
			continue
		}
		blkEntries, err := fs.ReadDir(fsys, filepath.Join("class/scsi_device", e.Name(), "device", "block"))
		if err != nil {
			continue
		}
		for _, b := range blkEntries {
			blocks = append(blocks, b.Name())
		}
	}
	return strings.Join(blocks, " ")
}

// findHIDNodes collects the hidraw and input nodes nested under an interface's
// per-HID directories.
func findHIDNodes(fsys fs.FS, ifacePath string) []string {
	entries, err := fs.ReadDir(fsys, ifacePath)
	if err != nil {
		return nil
	}
	var nodes []string
	for _, e := range entries {
		if !e.IsDir() || !hidDirRE.MatchString(e.Name()) {
			continue
		}
		hidPath := filepath.Join(ifacePath, e.Name())
		nodes = append(nodes, addDrvNodes(fsys, hidPath, "hidraw")...)
		if input := addDrvNodes(fsys, hidPath, "input"); len(input) != 0 {
			nodes = append(nodes, input...)
			continue
		}
		// Some drivers nest the input node one HID directory deeper.
		sub, err := fs.ReadDir(fsys, hidPath)
		if err != nil {
			continue
		}
		for _, s := range sub {
			if s.IsDir() && hidDirRE.MatchString(s.Name()) {
				nodes = append(nodes, addDrvNodes(fsys, filepath.Join(hidPath, s.Name()), "input")...)
			}
		}
	}
	return nodes
}

// addDrvNodes lists the nodes named drvnm* inside path/drvnm, for example the
// "hidraw0" entries under a HID directory's "hidraw" subdirectory.
func addDrvNodes(fsys fs.FS, path, drvnm string) []string {
	entries, err := fs.ReadDir(fsys, filepath.Join(path, drvnm))
	if err != nil {
		return nil
	}
	var nodes []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), drvnm) {
			nodes = append(nodes, e.Name())
		}
	}
	return nodes
}

func sysfsEnumerateDevices(ctx context.Context, path string) ([]*Device, error) {
	if path == "" {
		path = sysfsRootPath
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, fmt.Errorf("usb: failed to open sysfs root %s: %w", path, err)
	}
	//nolint:errcheck // read-only sysfs root; a close error is unactionable
	defer root.Close()
	sysfs := root.FS()

	matches, err := fs.Glob(sysfs, "bus/usb/devices/*")
	if err != nil {
		return nil, err
	}
	var roots []*Device
	for _, m := range matches {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		name := filepath.Base(m)
		if strings.HasPrefix(name, "usb") {
			rootDev, err := sysfsNewDevice(sysfs, m)
			if err != nil {
				slog.Warn("usb: skipping root hub", "path", m, "err", err)
				continue
			}
			roots = append(roots, rootDev)
		}
	}
	return roots, nil
}
