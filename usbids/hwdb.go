package usbids

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// ErrHWDBNotFound is returned by LoadHWDB when no hwdb.bin is found.
var ErrHWDBNotFound = errors.New("usbids: udev hwdb database not found")

// hwdbSearchPaths are the standard locations of udev's compiled hardware
// database, in preference order.
var hwdbSearchPaths = []string{
	"/etc/systemd/hwdb/hwdb.bin",
	"/etc/udev/hwdb.bin",
	"/usr/lib/systemd/hwdb/hwdb.bin",
	"/usr/lib/udev/hwdb.bin",
	"/lib/udev/hwdb.bin",
}

// hwdbSignature is the 8-byte magic at the start of a hwdb.bin file.
const hwdbSignature = "KSLPHHRH"

// hwdbNodeHeaderSize is the fixed size of a node header: prefix_off u64,
// children_count u8, padding[7], values_count u64.
const hwdbNodeHeaderSize = 24

// hwdbValueEntry2Size is the size of a v2 value entry: key_off u64,
// value_off u64, filename_off u64, line_number u32, file_priority u16,
// padding u16. A v1 entry is just the leading two offsets.
const hwdbValueEntry2Size = 32

// hwdbQueryBudget bounds the work of one query, counted as the nodes and values
// visited plus the bytes of the strings read. A real database needs a tiny
// fraction of it, but a crafted file whose child edges share subtrees would
// otherwise make the glob walk take exponential time.
const hwdbQueryBudget = 1 << 20

// hwdbProp is a matched property with the provenance used to order duplicates.
type hwdbProp struct {
	value        string
	filenameOff  uint64
	lineNumber   uint32
	filePriority uint16
}

// HWDB is udev's compiled hardware database, a fallback name source for systems
// without usb.ids. It holds vendor and product names keyed by the
// "usb:vVVVVpPPPP" modalias. Obtain one from LoadHWDB or ParseHWDB. Lookups on
// a nil or zero *HWDB return "".
//
// Note that hwdb carries no class, subclass, or protocol names.
type HWDB struct {
	data           []byte
	nodeSize       uint64
	childEntrySize uint64
	valueEntrySize uint64
	nodesRootOff   uint64
}

// LoadHWDB loads udev's hardware database from the first standard location that
// exists, returning ErrHWDBNotFound if none do.
func LoadHWDB() (*HWDB, error) {
	for _, path := range hwdbSearchPaths {
		data, err := os.ReadFile(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, err
		}
		return ParseHWDB(data)
	}
	return nil, ErrHWDBNotFound
}

// ParseHWDB validates and wraps a raw hwdb.bin image. The data is retained, not
// copied, so the caller must not mutate it afterwards.
func ParseHWDB(data []byte) (*HWDB, error) {
	if len(data) < 80 {
		return nil, errors.New("usbids: hwdb file too short")
	}
	if string(data[:8]) != hwdbSignature {
		return nil, errors.New("usbids: hwdb file has invalid signature")
	}
	h := &HWDB{
		data:           data,
		nodeSize:       binary.LittleEndian.Uint64(data[32:]),
		childEntrySize: binary.LittleEndian.Uint64(data[40:]),
		valueEntrySize: binary.LittleEndian.Uint64(data[48:]),
		nodesRootOff:   binary.LittleEndian.Uint64(data[56:]),
	}
	// Reject implausible sizes: too small means overlapping records, too large
	// risks overflow in offset arithmetic.
	if h.nodeSize < hwdbNodeHeaderSize || h.nodeSize > 4096 ||
		h.childEntrySize < 16 || h.childEntrySize > 4096 ||
		h.valueEntrySize < 16 || h.valueEntrySize > 4096 {
		return nil, errors.New("usbids: hwdb file has invalid header sizes")
	}
	if h.nodesRootOff >= uint64(len(data)) {
		return nil, errors.New("usbids: hwdb file has invalid root offset")
	}
	return h, nil
}

// Vendor returns the vendor name for vid, or "" if unknown. Like usbutils, it
// queries the modalias in uppercase hex with a trailing '*'.
func (h *HWDB) Vendor(vid uint16) string {
	if h == nil {
		return ""
	}
	return h.query(fmt.Sprintf("usb:v%04X*", vid))["ID_VENDOR_FROM_DATABASE"]
}

// Product returns the product name for the vid/pid pair, or "" if unknown.
func (h *HWDB) Product(vid, pid uint16) string {
	if h == nil {
		return ""
	}
	return h.query(fmt.Sprintf("usb:v%04Xp%04X*", vid, pid))["ID_MODEL_FROM_DATABASE"]
}

// Name returns a human-readable name for the vid and pid pair, combining the
// vendor and product names where known, or "" when neither is.
func (h *HWDB) Name(vid, pid uint16) string {
	vendor := h.Vendor(vid)
	product := h.Product(vid, pid)
	switch {
	case vendor != "" && product != "":
		return vendor + " " + product
	case vendor != "":
		return vendor
	default:
		return product
	}
}

// Lookup returns the hwdb properties matching a modalias such as
// "usb:v1D6Bp0002". The returned map is never nil and is empty when nothing
// matches.
func (h *HWDB) Lookup(modalias string) map[string]string {
	if h == nil {
		return map[string]string{}
	}
	return h.query(modalias)
}

// query returns the properties matching modalias. Every offset is
// bounds-checked, so a corrupt file yields no match rather than a panic.
func (h *HWDB) query(modalias string) map[string]string {
	if h == nil || len(h.data) == 0 {
		return map[string]string{}
	}
	props := map[string]hwdbProp{}
	h.search(modalias, props)
	out := make(map[string]string, len(props))
	for k, p := range props {
		out[k] = p.value
	}
	return out
}

// search collects into props the values of every node matching modalias. It
// walks the trie matching modalias against node prefixes, switching to glob
// matching when a prefix character or child edge is a wildcard.
func (h *HWDB) search(modalias string, props map[string]hwdbProp) {
	budget := hwdbQueryBudget

	off := h.nodesRootOff
	i := 0
	for budget > 0 {
		budget--
		n, ok := h.node(off)
		if !ok {
			return
		}
		p := 0
		if n.prefixOff != 0 {
			prefix := h.str(n.prefixOff, &budget)
			for p < len(prefix) {
				c := prefix[p]
				if c == '*' || c == '?' || c == '[' {
					h.fnmatchNode(off, p, nil, modalias[min(i+p, len(modalias)):], props, &budget)
					return
				}
				if c != byteAt(modalias, i+p) {
					return
				}
				p++
			}
			i += p
		}

		// A '*', '?' or '[' edge from this node starts a glob match.
		for _, wc := range []byte{'*', '?', '['} {
			if childOff, ok := h.childLookup(n, wc); ok {
				h.fnmatchNode(childOff, 0, []byte{wc}, modalias[min(i, len(modalias)):], props, &budget)
			}
		}

		if i >= len(modalias) {
			h.addValues(n, props, &budget)
			return
		}

		childOff, ok := h.childLookup(n, modalias[i])
		if !ok {
			return
		}
		off = childOff
		i++
	}
}

// fnmatchNode reconstructs the glob pattern stored in the subtree at nodeOff,
// matches it against search, and collects the values of matching nodes. buf
// grows by at least one byte per level, so its length cap bounds recursion
// depth even for a cyclic file, and budget bounds the total work.
func (h *HWDB) fnmatchNode(nodeOff uint64, p int, buf []byte, search string, props map[string]hwdbProp, budget *int) {
	if len(buf) > 4096 || *budget <= 0 {
		return
	}
	*budget--
	n, ok := h.node(nodeOff)
	if !ok {
		return
	}
	if n.prefixOff != 0 {
		prefix := h.str(n.prefixOff, budget)
		if p > len(prefix) {
			p = len(prefix)
		}
		buf = append(buf, prefix[p:]...)
	}

	for c := range int(n.childrenCount) {
		ec, childOff, ok := h.childEntry(n, c)
		if !ok {
			break
		}
		h.fnmatchNode(childOff, 0, append(buf, ec), search, props, budget)
	}

	if n.valuesCount > 0 && *budget > 0 {
		*budget -= len(buf)
		if fnmatch(string(buf), search) {
			h.addValues(n, props, budget)
		}
	}
}

// addValues copies every value entry of n into props. Keys carry a leading-space
// prefix, which is stripped; keys with any other prefix are reserved and
// ignored. With v2 entries a duplicate key keeps the higher-precedence value,
// as sd-hwdb's hwdb_add_property does; with v1 entries the last match wins.
func (h *HWDB) addValues(n hwdbNode, props map[string]hwdbProp, budget *int) {
	v2 := h.valueEntrySize >= hwdbValueEntry2Size
	for v := uint64(0); v < n.valuesCount && *budget > 0; v++ {
		*budget--
		keyOff, valueOff, ok := h.valueEntry(n, v)
		if !ok {
			return
		}
		key := h.str(keyOff, budget)
		if len(key) == 0 || key[0] != ' ' {
			continue
		}
		prop := hwdbProp{value: h.str(valueOff, budget)}
		if v2 {
			if prop.filenameOff, prop.lineNumber, prop.filePriority, ok = h.valueEntry2(n, v); !ok {
				return
			}
			if old, dup := props[key[1:]]; dup && prop.lowerThan(old) {
				continue
			}
		}
		props[key[1:]] = prop
	}
}

// lowerThan reports whether p loses to old for the same key. A zero file
// priority marks data from before priorities existed, which is ordered by
// filename offset instead: files were compiled in priority order, so a higher
// offset means a higher-priority file. The line number breaks ties.
func (p hwdbProp) lowerThan(old hwdbProp) bool {
	if p.filePriority == 0 {
		return p.filenameOff < old.filenameOff ||
			(p.filenameOff == old.filenameOff && p.lineNumber < old.lineNumber)
	}
	return p.filePriority < old.filePriority ||
		(p.filePriority == old.filePriority && p.lineNumber < old.lineNumber)
}

// hwdbNode is a parsed trie node header.
type hwdbNode struct {
	off           uint64
	prefixOff     uint64
	childrenCount uint8
	valuesCount   uint64
}

// node parses the node header at the absolute offset off.
func (h *HWDB) node(off uint64) (hwdbNode, bool) {
	if !h.inBounds(off, hwdbNodeHeaderSize) {
		return hwdbNode{}, false
	}
	return hwdbNode{
		off:           off,
		prefixOff:     binary.LittleEndian.Uint64(h.data[off:]),
		childrenCount: h.data[off+8],
		valuesCount:   binary.LittleEndian.Uint64(h.data[off+16:]),
	}, true
}

// childEntry returns the edge byte and child offset of n's i-th child.
func (h *HWDB) childEntry(n hwdbNode, i int) (c byte, childOff uint64, ok bool) {
	base := n.off + h.nodeSize + uint64(i)*h.childEntrySize
	if !h.inBounds(base, 16) { // trie_child_entry_f: c u8 + padding[7] + child_off u64
		return 0, 0, false
	}
	return h.data[base], binary.LittleEndian.Uint64(h.data[base+8:]), true
}

// valueEntry returns the key and value string offsets of n's i-th value. Only
// the leading pair is read; version-specific trailing fields are skipped.
func (h *HWDB) valueEntry(n hwdbNode, i uint64) (keyOff, valueOff uint64, ok bool) {
	base := n.off + h.nodeSize + uint64(n.childrenCount)*h.childEntrySize + i*h.valueEntrySize
	if !h.inBounds(base, 16) {
		return 0, 0, false
	}
	return binary.LittleEndian.Uint64(h.data[base:]), binary.LittleEndian.Uint64(h.data[base+8:]), true
}

// valueEntry2 returns the v2 provenance fields of n's i-th value. The caller
// checks that the value-entry stride is at least hwdbValueEntry2Size.
func (h *HWDB) valueEntry2(n hwdbNode, i uint64) (filenameOff uint64, lineNumber uint32, filePriority uint16, ok bool) {
	base := n.off + h.nodeSize + uint64(n.childrenCount)*h.childEntrySize + i*h.valueEntrySize
	if !h.inBounds(base, hwdbValueEntry2Size) {
		return 0, 0, 0, false
	}
	return binary.LittleEndian.Uint64(h.data[base+16:]),
		binary.LittleEndian.Uint32(h.data[base+24:]),
		binary.LittleEndian.Uint16(h.data[base+28:]),
		true
}

// childLookup binary-searches n's children (sorted by edge byte) for c.
func (h *HWDB) childLookup(n hwdbNode, c byte) (uint64, bool) {
	lo, hi := 0, int(n.childrenCount)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		ec, childOff, ok := h.childEntry(n, mid)
		if !ok {
			return 0, false
		}
		switch {
		case ec < c:
			lo = mid + 1
		case ec > c:
			hi = mid
		default:
			return childOff, true
		}
	}
	return 0, false
}

// str returns the NUL-terminated string at the absolute offset off, or "" if off
// is out of range, and charges its length to budget.
func (h *HWDB) str(off uint64, budget *int) string {
	if off >= uint64(len(h.data)) {
		return ""
	}
	b := h.data[off:]
	if before, _, ok := bytes.Cut(b, []byte{0}); ok {
		b = before
	}
	*budget -= len(b)
	return string(b)
}

// inBounds reports whether [off, off+size) lies within the data.
func (h *HWDB) inBounds(off, size uint64) bool {
	n := uint64(len(h.data))
	return off <= n && size <= n-off
}

// byteAt returns s[i], or 0 when i is out of range.
func byteAt(s string, i int) byte {
	if i < 0 || i >= len(s) {
		return 0
	}
	return s[i]
}

// fnmatch reports whether pattern matches name using POSIX fnmatch(3) semantics
// with no flags: '*' matches any byte sequence, '?' any single byte, '[...]' is a
// bracket expression with '!' or '^' negation and 'a-z' ranges, and '\' escapes
// the following byte.
func fnmatch(pattern, name string) bool {
	var px, nx int
	starPx, starNx := -1, -1
	for nx < len(name) {
		if px < len(pattern) && pattern[px] == '*' {
			starPx, starNx = px, nx
			px++
			continue
		}
		if px < len(pattern) {
			if ok, adv := matchOne(pattern[px:], name[nx]); ok {
				px += adv
				nx++
				continue
			}
		}
		if starPx >= 0 {
			px = starPx + 1
			starNx++
			nx = starNx
			continue
		}
		return false
	}
	for px < len(pattern) && pattern[px] == '*' {
		px++
	}
	return px == len(pattern)
}

// matchOne matches the single non-'*' token at the start of pattern against c,
// returning whether it matched and how many pattern bytes it consumed.
func matchOne(pattern string, c byte) (bool, int) {
	switch pattern[0] {
	case '?':
		return true, 1
	case '[':
		ok, n := matchBracket(pattern, c)
		if n == 0 { // unterminated: treat '[' as a literal
			return c == '[', 1
		}
		return ok, n
	case '\\':
		if len(pattern) >= 2 {
			return pattern[1] == c, 2
		}
		return c == '\\', 1
	default:
		return pattern[0] == c, 1
	}
}

// matchBracket matches the bracket expression at the start of pattern against c,
// returning whether it matched and the length of the expression including the
// closing ']'. A length of 0 means the bracket is unterminated.
func matchBracket(pattern string, c byte) (bool, int) {
	i := 1
	var negate bool
	if i < len(pattern) && (pattern[i] == '!' || pattern[i] == '^') {
		negate = true
		i++
	}
	var matched, first bool
	first = true
	for i < len(pattern) {
		ch := pattern[i]
		if ch == ']' && !first {
			i++
			if negate {
				return !matched, i
			}
			return matched, i
		}
		first = false
		if i+2 < len(pattern) && pattern[i+1] == '-' && pattern[i+2] != ']' {
			if pattern[i] <= c && c <= pattern[i+2] {
				matched = true
			}
			i += 3
			continue
		}
		if ch == c {
			matched = true
		}
		i++
	}
	return false, 0
}
