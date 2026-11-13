package main

import (
	"fmt"
	"io"
	"strings"

	"samuelks.com/usb"
	"samuelks.com/usb/usbids"
)

// classHub is the hub base class code (bDeviceClass).
const classHub = 0x09

// describeDevices writes an indented, human-readable description of each device
// and its interfaces, endpoints, and children to w. Either of ids and hwdb may be
// nil.
func describeDevices(w io.Writer, devs []*usb.Device, ids *usbids.IDs, hwdb *usbids.HWDB) error {
	ew := &errWriter{w: w}
	for _, d := range devs {
		describeDevice(ew, d, ids, hwdb, 0)
	}
	return ew.err
}

func describeDevice(w *errWriter, d *usb.Device, ids *usbids.IDs, hwdb *usbids.HWDB, level int) {
	ind := strings.Repeat("  ", level)
	name := d.Name(ids, hwdb)
	var hub string
	if d.Class == classHub {
		hub = " (hub)"
	}
	w.printf("%sBus %03d Device %03d Port %d: ID %04x:%04x %s%s\n",
		ind, d.BusNum, d.DevNum, d.Port, d.VendorID, d.ProductID, name, hub)

	ind2 := ind + "  "
	w.printf("%sClass %02x%s, USB %s, %s Mbps, %s",
		ind2, byte(d.Class), nameSuffix(ids.Class(byte(d.Class))),
		orDash(d.USBVersion), orDash(d.Speed), orDash(d.MaxPower))
	if d.Wakeup != "" {
		w.printf(", wakeup %s", d.Wakeup)
	}
	w.printf("\n")
	if d.Serial != "" {
		w.printf("%sSerial: %s\n", ind2, d.Serial)
	}

	for _, iface := range d.Interfaces {
		describeInterface(w, iface, ids, level+1)
	}
	for _, child := range d.Children {
		describeDevice(w, child, ids, hwdb, level+1)
	}
}

func describeInterface(w *errWriter, iface *usb.Interface, ids *usbids.IDs, level int) {
	ind := strings.Repeat("  ", level)
	proto := ids.ClassName(byte(iface.Class), byte(iface.SubClass), byte(iface.Protocol))
	w.printf("%sInterface %d: %02x:%02x:%02x%s, %d endpoint(s)",
		ind, iface.Number, byte(iface.Class), byte(iface.SubClass), byte(iface.Protocol),
		nameSuffix(proto), iface.NumEndpoints)
	if iface.Driver != "" {
		w.printf(", driver %s", iface.Driver)
	}
	if len(iface.DevNodes) != 0 {
		w.printf(", nodes [%s]", strings.Join(iface.DevNodes, " "))
	}
	w.printf("\n")
	for _, ep := range iface.Endpoints {
		describeEndpoint(w, ep, level+1)
	}
}

func describeEndpoint(w *errWriter, ep *usb.Endpoint, level int) {
	ind := strings.Repeat("  ", level)
	typ := ep.Type
	if typ == "" {
		typ = endpointTypeName(ep.Attributes)
	}
	w.printf("%sEndpoint 0x%02x %s %s, maxpkt %d, interval %d\n",
		ind, ep.Address, endpointDir(ep.Address), typ, ep.MaxPacketSize, ep.Interval)
}

// endpointDir reports the direction encoded in a bEndpointAddress.
func endpointDir(address byte) string {
	if address&0x80 != 0 {
		return "IN"
	}
	return "OUT"
}

// endpointTypeName decodes the transfer-type bits of bmAttributes.
func endpointTypeName(attributes byte) string {
	switch attributes & 0x03 {
	case 0:
		return "Control"
	case 1:
		return "Isoc"
	case 2:
		return "Bulk"
	default:
		return "Interrupt"
	}
}

// nameSuffix renders name as " (name)", or "" when name is empty.
func nameSuffix(name string) string {
	if name == "" {
		return ""
	}
	return " (" + name + ")"
}

// orDash returns s, or "-" when s is empty.
func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// errWriter wraps an io.Writer and records the first write error.
type errWriter struct {
	w   io.Writer
	err error
}

func (ew *errWriter) printf(format string, a ...any) {
	if ew.err != nil {
		return
	}
	_, ew.err = fmt.Fprintf(ew.w, format, a...)
}
