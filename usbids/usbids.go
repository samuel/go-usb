// Package usbids resolves USB vendor, product, and class names from the
// usb.ids database and, for vendor and product names, from udev's compiled
// hwdb as a fallback. It does not depend on package usb; *IDs and *HWDB
// satisfy usb.NameSource.
package usbids

import (
	"bufio"
	"errors"
	"io"
	"io/fs"
	"os"
	"strconv"
)

// ErrIDsNotFound is returned by LoadIDs when no usb.ids database is found.
var ErrIDsNotFound = errors.New("usbids: usb.ids database not found")

// idsSearchPaths are the standard locations of the usb.ids database, in
// preference order.
var idsSearchPaths = []string{
	"/usr/share/hwdata/usb.ids",
	"/usr/share/misc/usb.ids",
	"/var/lib/usbutils/usb.ids",
	"/usr/share/usb.ids",
	"/usr/local/share/usbids/usb.ids", // FreeBSD misc/usbids port
}

// IDs is a parsed usb.ids database mapping numeric vendor, product, and class
// codes to human-readable names. Obtain one from LoadIDs or ParseIDs. Lookups
// on a nil or zero *IDs return "".
type IDs struct {
	vendors    map[uint16]string
	products   map[uint32]string // key: productKey(vid, pid)
	classes    map[byte]string   // base class code -> name
	subclasses map[uint16]string // key: subclassKey(class, subclass)
	protocols  map[uint32]string // key: protocolKey(class, subclass, protocol)
}

func productKey(vid, pid uint16) uint32 {
	return uint32(vid)<<16 | uint32(pid)
}

func subclassKey(class, subclass byte) uint16 {
	return uint16(class)<<8 | uint16(subclass)
}

func protocolKey(class, subclass, protocol byte) uint32 {
	return uint32(class)<<16 | uint32(subclass)<<8 | uint32(protocol)
}

// LoadIDs parses the usb.ids database from the first standard location that
// exists, returning ErrIDsNotFound if none do.
func LoadIDs() (*IDs, error) {
	for _, path := range idsSearchPaths {
		f, err := os.Open(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, err
		}
		ids, parseErr := ParseIDs(f)
		closeErr := f.Close()
		if parseErr != nil {
			return nil, parseErr
		}
		if closeErr != nil {
			return nil, closeErr
		}
		return ids, nil
	}
	return nil, ErrIDsNotFound
}

// idsSection is the kind of column-zero section the parser is inside, which
// determines how tab-indented sub-entries are interpreted.
type idsSection int

const (
	sectionOther idsSection = iota
	sectionVendor
	sectionClass
)

// ParseIDs parses a usb.ids database. Vendors appear at column zero as
// "VVVV  Name" with tab-indented "PPPP  Name" products; class sections are
// headed by "C CC  Name" with single-tab subclasses and double-tab protocols.
// Other sections are ignored.
func ParseIDs(r io.Reader) (*IDs, error) {
	ids := &IDs{
		vendors:    map[uint16]string{},
		products:   map[uint32]string{},
		classes:    map[byte]string{},
		subclasses: map[uint16]string{},
		protocols:  map[uint32]string{},
	}
	var (
		section   idsSection
		curVendor uint16
		curClass  byte
		curSub    byte
	)

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		// ScanLines already drops the \r of a CRLF line ending.
		line := sc.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		if line[0] == '\t' {
			if len(line) < 2 {
				continue
			}
			if line[1] == '\t' {
				// A protocol within the current class section.
				if section == sectionClass {
					if proto, name, ok := parseHexNameLine(line[2:]); ok {
						ids.protocols[protocolKey(curClass, curSub, proto)] = name
					}
				}
				continue
			}
			// A product under a vendor, or a subclass within a class.
			switch section {
			case sectionVendor:
				if pid, name, ok := parseIDLine(line[1:]); ok {
					ids.products[productKey(curVendor, pid)] = name
				}
			case sectionClass:
				if sub, name, ok := parseHexNameLine(line[1:]); ok {
					curSub = sub
					ids.subclasses[subclassKey(curClass, sub)] = name
				}
			}
			continue
		}
		// A vendor, a class section header, or another section that ends the
		// current context.
		if vid, name, ok := parseIDLine(line); ok {
			section = sectionVendor
			curVendor = vid
			ids.vendors[vid] = name
			continue
		}
		if code, name, ok := parseClassLine(line); ok {
			section = sectionClass
			curClass = code
			curSub = 0
			ids.classes[code] = name
			continue
		}
		section = sectionOther
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

// parseIDLine parses a "XXXX  Name" vendor or product record.
func parseIDLine(s string) (uint16, string, bool) {
	if len(s) < 6 || s[4] != ' ' || s[5] != ' ' {
		return 0, "", false
	}
	v, err := strconv.ParseUint(s[:4], 16, 16)
	if err != nil {
		return 0, "", false
	}
	return uint16(v), s[6:], true
}

// parseClassLine parses a "C CC  Name" class section header.
func parseClassLine(s string) (byte, string, bool) {
	if len(s) < 2 || s[0] != 'C' || s[1] != ' ' {
		return 0, "", false
	}
	return parseHexNameLine(s[2:])
}

// parseHexNameLine parses a "HH  Name" record.
func parseHexNameLine(s string) (byte, string, bool) {
	if len(s) < 4 || s[2] != ' ' || s[3] != ' ' {
		return 0, "", false
	}
	v, err := strconv.ParseUint(s[:2], 16, 8)
	if err != nil {
		return 0, "", false
	}
	return byte(v), s[4:], true
}

// Vendor returns the vendor name for vid, or "" if unknown.
func (db *IDs) Vendor(vid uint16) string {
	if db == nil {
		return ""
	}
	return db.vendors[vid]
}

// Product returns the product name for the vid/pid pair, or "" if unknown.
func (db *IDs) Product(vid, pid uint16) string {
	if db == nil {
		return ""
	}
	return db.products[productKey(vid, pid)]
}

// Class returns the name of a base class code, or "" if unknown.
func (db *IDs) Class(code byte) string {
	if db == nil {
		return ""
	}
	return db.classes[code]
}

// ClassName returns the most specific name known for a class, subclass, and
// protocol triple: the protocol name, else the subclass name, else the base
// class name, else "".
func (db *IDs) ClassName(class, subclass, protocol byte) string {
	if db == nil {
		return ""
	}
	if name := db.protocols[protocolKey(class, subclass, protocol)]; name != "" {
		return name
	}
	if name := db.subclasses[subclassKey(class, subclass)]; name != "" {
		return name
	}
	return db.classes[class]
}

// Name returns a human-readable name for the vid and pid pair, combining the
// vendor and product names where known, or "" when neither is.
func (db *IDs) Name(vid, pid uint16) string {
	vendor := db.Vendor(vid)
	product := db.Product(vid, pid)
	switch {
	case vendor != "" && product != "":
		return vendor + " " + product
	case vendor != "":
		return vendor
	default:
		return product
	}
}
