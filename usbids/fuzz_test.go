package usbids

import (
	"bytes"
	"fmt"
	"reflect"
	"testing"
	"time"
)

// formatIDs writes db in the usb.ids format. The lines end in CRLF so that a
// name ending in \r keeps it.
func formatIDs(db *IDs) []byte {
	var b bytes.Buffer
	products := map[uint16][]uint32{}
	for key := range db.products {
		vid := uint16(key >> 16)
		products[vid] = append(products[vid], key)
	}
	for vid, name := range db.vendors {
		fmt.Fprintf(&b, "%04x  %s\r\n", vid, name)
		for _, key := range products[vid] {
			fmt.Fprintf(&b, "\t%04x  %s\r\n", uint16(key), db.products[key])
		}
	}

	protocols := map[uint16][]uint32{}
	for key := range db.protocols {
		sub := uint16(key >> 8)
		protocols[sub] = append(protocols[sub], key)
	}
	writeProtocols := func(sub uint16) {
		for _, key := range protocols[sub] {
			fmt.Fprintf(&b, "\t\t%02x  %s\r\n", byte(key), db.protocols[key])
		}
	}
	subclasses := map[byte][]uint16{}
	for key := range db.subclasses {
		class := byte(key >> 8)
		subclasses[class] = append(subclasses[class], key)
	}
	for class, name := range db.classes {
		fmt.Fprintf(&b, "C %02x  %s\r\n", class, name)
		// Protocols before any subclass line belong to subclass 0.
		writeProtocols(subclassKey(class, 0))
		for _, key := range subclasses[class] {
			fmt.Fprintf(&b, "\t%02x  %s\r\n", byte(key), db.subclasses[key])
			writeProtocols(key)
		}
	}
	return b.Bytes()
}

func FuzzParseIDs(f *testing.F) {
	f.Add([]byte(sampleIDs))
	f.Add(bytes.ReplaceAll([]byte(sampleIDs), []byte("\n"), []byte("\r\n")))
	f.Add([]byte("C 03  Class\n\t\t01  Protocol before a subclass\n"))
	f.Add([]byte("\n\t\n\t\t\n12\nzzzz  Not hex\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		ids, err := ParseIDs(bytes.NewReader(b))
		if err != nil {
			return // a line over the scanner's limit
		}
		again, err := ParseIDs(bytes.NewReader(formatIDs(ids)))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(again, ids) {
			t.Errorf("reparsed as %+v, want %+v", again, ids)
		}
	})
}

// FuzzParseHWDB checks that no image makes a lookup panic or run for long.
func FuzzParseHWDB(f *testing.F) {
	for _, stride := range []int{16, 32, 40} {
		f.Add(buildHWDB(stride, sampleHWDBEntries), "usb:v1D6Bp0002")
	}
	globs := []hwdbEntry{
		{pattern: "usb:v[01]D6B*", key: "A", value: "bracket"},
		{pattern: "usb:v?D6[!A-F]*", key: "B", value: "negated range"},
		{pattern: `usb:v1D6B\*`, key: "C", value: "escape"},
		{pattern: "*p0002*", key: "D", value: "leading star"},
	}
	f.Add(buildHWDB(32, globs), "usb:v1D6Bp0002")
	f.Add(sharedSubtreeHWDB(64, 1, 4), "usb:v1D6B")
	f.Add(sharedSubtreeHWDB(16, 64, 1024), "usb:v1D6B")
	f.Fuzz(func(t *testing.T, data []byte, modalias string) {
		h, err := ParseHWDB(data)
		if err != nil {
			return
		}
		modalias = modalias[:min(len(modalias), 256)]
		start := time.Now()
		h.Lookup(modalias)
		if name, vendor := h.Name(0x1d6b, 2), h.Vendor(0x1d6b); len(name) < len(vendor) {
			t.Errorf("Name %q lacks the vendor %q", name, vendor)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Errorf("lookups took %v", elapsed)
		}
	})
}
