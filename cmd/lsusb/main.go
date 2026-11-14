// Command lsusb lists the USB devices on the system.
//
// Usage:
//
//	lsusb                           # one line per device
//	lsusb -t                        # the bus topology as a tree
//	lsusb -v                        # a full hierarchical dump
//	lsusb -ids <path>               # use a specific usb.ids database
//	lsusb -hwdb <path>              # use a specific udev hwdb.bin
//	lsusb -vid 0x1234 -pid 0x5678   # also open that device and print its details
//
// It only reads. With -vid/-pid it opens the device and issues standard
// GET_DESCRIPTOR and GET_CONFIGURATION control requests; it claims no
// interface and performs no bulk, interrupt, or isochronous transfers.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"strconv"
	"strings"

	"samuelks.com/usb"
	"samuelks.com/usb/usbids"
)

// parseHex parses a hex string, with or without a "0x" prefix.
func parseHex(s string, base, bitSize int) (uint64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, strconv.ErrSyntax
	}
	// Strip only a 0x/0X prefix; leading zeros are digits.
	if rest, ok := strings.CutPrefix(s, "0x"); ok {
		s = rest
	} else {
		s = strings.TrimPrefix(s, "0X")
	}
	return strconv.ParseUint(s, base, bitSize)
}

func main() {
	tree := flag.Bool("t", false, "print devices as a tree (like lsusb -t)")
	verbose := flag.Bool("v", false, "verbose: dump full device details instead of the lsusb-style list")
	idsPath := flag.String("ids", "", "path to a usb.ids database (default: search standard locations)")
	hwdbPath := flag.String("hwdb", "", "path to a udev hwdb.bin used as a name fallback when usb.ids is missing (default: search standard locations)")
	vidFlag := flag.String("vid", "", "vendor ID (e.g. 0x1234) of a device to open and inspect")
	pidFlag := flag.String("pid", "", "product ID (e.g. 0x5678) of a device to open and inspect")
	flag.Parse()

	ctx := context.Background()

	usbCtx := usb.NewContext()
	//nolint:errcheck // nothing to do with a close error at program exit
	defer usbCtx.Close()

	devs, err := usbCtx.EnumerateDevices(ctx)
	if err != nil {
		log.Fatal(err)
	}

	ids := loadIDs(*idsPath)
	hwdb := loadHWDB(*hwdbPath)
	switch {
	case *tree:
		treeDevices(os.Stdout, devs, ids)
	case *verbose:
		if err := describeDevices(os.Stdout, devs, ids, hwdb); err != nil {
			log.Fatal(err)
		}
	default:
		listDevices(os.Stdout, devs, ids, hwdb)
	}

	if *vidFlag != "" {
		inspect(ctx, usbCtx, *vidFlag, *pidFlag)
	}
}

// loadIDs loads the usb.ids name database, from path if given, otherwise from the
// standard locations. A missing database returns nil, and names then fall back to
// hwdb and the devices' own descriptor strings.
func loadIDs(path string) *usbids.IDs {
	if path != "" {
		f, err := os.Open(path)
		if err != nil {
			log.Printf("usb.ids: %v", err)
			return nil
		}
		defer func() {
			if err := f.Close(); err != nil {
				log.Printf("usb.ids: %v", err)
			}
		}()
		ids, err := usbids.ParseIDs(f)
		if err != nil {
			log.Printf("usb.ids: %v", err)
			return nil
		}
		return ids
	}
	ids, err := usbids.LoadIDs()
	if err != nil && !errors.Is(err, usbids.ErrIDsNotFound) {
		log.Printf("usb.ids: %v", err)
	}
	return ids
}

// loadHWDB loads udev's compiled hardware database, from path if given, otherwise
// from the standard locations. A missing database returns nil.
func loadHWDB(path string) *usbids.HWDB {
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			log.Printf("hwdb: %v", err)
			return nil
		}
		hwdb, err := usbids.ParseHWDB(data)
		if err != nil {
			log.Printf("hwdb: %v", err)
			return nil
		}
		return hwdb
	}
	hwdb, err := usbids.LoadHWDB()
	if err != nil && !errors.Is(err, usbids.ErrHWDBNotFound) {
		log.Printf("hwdb: %v", err)
	}
	return hwdb
}

// listDevices prints one line per device, sorted by bus then device number:
//
//	Bus 001 Device 005: ID 0922:0020 Dymo-CoStar Corp. LabelWriter 450
//
// The name is omitted when none is known.
func listDevices(w io.Writer, roots []*usb.Device, ids *usbids.IDs, hwdb *usbids.HWDB) {
	var all []*usb.Device
	var collect func(devs []*usb.Device)
	collect = func(devs []*usb.Device) {
		for _, d := range devs {
			all = append(all, d)
			collect(d.Children)
		}
	}
	collect(roots)

	slices.SortFunc(all, func(a, b *usb.Device) int {
		if c := cmp.Compare(a.BusNum, b.BusNum); c != 0 {
			return c
		}
		return cmp.Compare(a.DevNum, b.DevNum)
	})

	for _, d := range all {
		name := d.Name(ids, hwdb)
		line := fmt.Sprintf("Bus %03d Device %03d: ID %04x:%04x", d.BusNum, d.DevNum, d.VendorID, d.ProductID)
		if name != "" {
			line += " " + name
		}
		//nolint:errcheck // best-effort write to stdout
		fmt.Fprintln(w, line)
	}
}

// treeDevices prints the device tree:
//
//	/:  Bus 001.Port 001: Dev 001, Class=root_hub, Driver=xhci_hcd/16p, 480M
//	    |__ Port 007: Dev 002, If 0, Class=Hub, Driver=hub/4p, 480M
//
// Root hubs get one line; every other device gets one line per interface, or
// one line using the device class when it has no interfaces, indented by depth.
func treeDevices(w io.Writer, roots []*usb.Device, ids *usbids.IDs) {
	sorted := slices.Clone(roots)
	slices.SortFunc(sorted, func(a, b *usb.Device) int { return cmp.Compare(a.BusNum, b.BusNum) })
	for _, root := range sorted {
		writef(w, "/:  Bus %03d.Port %03d: Dev %03d, Class=root_hub, Driver=%s, %sM\n",
			root.BusNum, root.Port, root.DevNum,
			driverWithPorts(root.HostControllerDriver, root.NumPorts), root.Speed)
		treeChildren(w, root, ids, 1)
	}
}

func treeChildren(w io.Writer, parent *usb.Device, ids *usbids.IDs, depth int) {
	kids := slices.Clone(parent.Children)
	slices.SortFunc(kids, func(a, b *usb.Device) int { return cmp.Compare(a.Port, b.Port) })
	indent := strings.Repeat(" ", depth*4)
	for _, d := range kids {
		ifaces := slices.Clone(d.Interfaces)
		slices.SortFunc(ifaces, func(a, b *usb.Interface) int { return cmp.Compare(a.Number, b.Number) })
		for _, iface := range ifaces {
			writef(w, "%s|__ Port %03d: Dev %03d, If %d, Class=%s, Driver=%s, %sM\n",
				indent, d.Port, d.DevNum, iface.Number, className(ids, byte(iface.Class)),
				driverWithPorts(iface.Driver, d.NumPorts), d.Speed)
		}
		if len(ifaces) == 0 {
			writef(w, "%s|__ Port %03d: Dev %03d, Class=%s, Driver=%s, %sM\n",
				indent, d.Port, d.DevNum, className(ids, byte(d.Class)),
				driverWithPorts("", d.NumPorts), d.Speed)
		}
		treeChildren(w, d, ids, depth+1)
	}
}

// driverWithPorts appends a hub's port count to its driver name, as in "hub/4p",
// and names an unbound interface "[none]", as usbutils does.
func driverWithPorts(driver string, numPorts int) string {
	if driver == "" {
		return "[none]"
	}
	if numPorts > 0 {
		return fmt.Sprintf("%s/%dp", driver, numPorts)
	}
	return driver
}

// className resolves a class code through usb.ids, then a built-in table, then a
// hex code.
func className(ids *usbids.IDs, code byte) string {
	if name := ids.Class(code); name != "" {
		return name
	}
	if name := builtinClass[code]; name != "" {
		return name
	}
	return fmt.Sprintf("0x%02x", code)
}

// builtinClass names the common base classes, for when usb.ids is absent.
var builtinClass = map[byte]string{
	0x00: "(Defined at Interface level)",
	0x01: "Audio",
	0x02: "Communications",
	0x03: "Human Interface Device",
	0x05: "Physical Interface Device",
	0x06: "Imaging",
	0x07: "Printer",
	0x08: "Mass Storage",
	0x09: "Hub",
	0x0a: "CDC Data",
	0x0b: "Chip/SmartCard",
	0x0e: "Video",
	0xe0: "Wireless",
	0xef: "Miscellaneous Device",
	0xff: "Vendor Specific Class",
}

// writef writes a formatted line to w, ignoring write errors.
func writef(w io.Writer, format string, args ...any) {
	//nolint:errcheck // best-effort write to stdout
	fmt.Fprintf(w, format, args...)
}
