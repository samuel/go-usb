package usbids

import (
	"encoding/binary"
	"slices"
	"testing"
)

// hwdbEntry is a (glob pattern, key, value) triple inserted into a test database.
type hwdbEntry struct {
	pattern, key, value string
}

// rnode is a radix-trie node used by buildHWDB. prefix is the full edge label from
// the parent, empty only for the root, and children branch on distinct first
// bytes. Compression makes prefixes multi-byte and lands a pattern's trailing '*'
// inside a prefix, so serializing this tree exercises the reader's prefix and
// wildcard-in-prefix paths the way a real hwdb.bin does.
type rnode struct {
	prefix   string
	children []*rnode
	values   [][2]string
}

func commonPrefix(a, b string) int {
	n := min(len(a), len(b))
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	return i
}

func (n *rnode) insert(key string, vals [][2]string) {
	if key == "" {
		n.values = append(n.values, vals...)
		return
	}
	for _, c := range n.children {
		if c.prefix[0] != key[0] {
			continue
		}
		cp := commonPrefix(key, c.prefix)
		if cp == len(c.prefix) {
			c.insert(key[cp:], vals)
			return
		}
		// Split c: it keeps the shared head, its old content moving to a tail
		// child.
		tail := &rnode{prefix: c.prefix[cp:], children: c.children, values: c.values}
		c.prefix = c.prefix[:cp]
		c.children = []*rnode{tail}
		c.values = nil
		c.insert(key[cp:], vals)
		return
	}
	n.children = append(n.children, &rnode{prefix: key, values: vals})
}

// buildHWDB serializes entries into a hwdb.bin image with the given value-entry
// stride, 16 for the v1 layout or 40 for the versioned one. The layout is an
// 80-byte header, the nodes, then the strings, with all offsets absolute.
func buildHWDB(valueEntrySize int, entries []hwdbEntry) []byte {
	const (
		headerSize = 80
		nodeHdr    = 24
		childSize  = 16
	)

	root := &rnode{}
	for _, e := range entries {
		root.insert(e.pattern, [][2]string{{e.key, e.value}})
	}

	// Pass 1: a deterministic order, root first, children sorted by edge byte.
	var order []*rnode
	var walk func(n *rnode)
	walk = func(n *rnode) {
		order = append(order, n)
		slices.SortFunc(n.children, func(a, b *rnode) int { return int(a.prefix[0]) - int(b.prefix[0]) })
		for _, c := range n.children {
			walk(c)
		}
	}
	walk(root)

	// sysPrefix is the node's stored prefix. The parent's child entry holds the
	// edge byte, so a node stores everything after it; the root has no edge byte.
	sysPrefix := func(n *rnode) string {
		if n == root {
			return n.prefix
		}
		return n.prefix[1:]
	}

	// Pass 2: assign each node an absolute offset.
	nodeOff := map[*rnode]uint64{}
	cursor := uint64(headerSize)
	for _, n := range order {
		nodeOff[n] = cursor
		cursor += nodeHdr + uint64(len(n.children))*childSize + uint64(len(n.values))*uint64(valueEntrySize)
	}
	nodesLen := cursor - headerSize
	stringsStart := cursor

	// Strings are interned with absolute offsets. The empty string goes first so
	// empty prefixes get a valid non-zero offset pointing at a NUL, as a real
	// hwdb.bin does: offset 0 is the signature, never a string.
	strOff := map[string]uint64{}
	var strbuf []byte
	intern := func(s string) uint64 {
		if off, ok := strOff[s]; ok {
			return off
		}
		off := stringsStart + uint64(len(strbuf))
		strOff[s] = off
		strbuf = append(strbuf, s...)
		strbuf = append(strbuf, 0)
		return off
	}
	intern("")

	// Pass 3: write the nodes.
	nodes := make([]byte, nodesLen)
	for _, n := range order {
		base := nodeOff[n] - headerSize
		binary.LittleEndian.PutUint64(nodes[base:], intern(sysPrefix(n)))
		nodes[base+8] = byte(len(n.children))
		binary.LittleEndian.PutUint64(nodes[base+16:], uint64(len(n.values)))
		p := base + nodeHdr
		for _, c := range n.children { // sorted by edge byte in pass 1
			nodes[p] = c.prefix[0]
			binary.LittleEndian.PutUint64(nodes[p+8:], nodeOff[c])
			p += childSize
		}
		for _, kv := range n.values {
			// Real hwdb stores keys with a leading-space prefix.
			binary.LittleEndian.PutUint64(nodes[p:], intern(" "+kv[0]))
			binary.LittleEndian.PutUint64(nodes[p+8:], intern(kv[1]))
			p += uint64(valueEntrySize) // any v2 trailing fields stay zero
		}
	}

	hdr := make([]byte, headerSize)
	copy(hdr, hwdbSignature)
	binary.LittleEndian.PutUint64(hdr[8:], 1)                                        // tool_version
	binary.LittleEndian.PutUint64(hdr[16:], headerSize+nodesLen+uint64(len(strbuf))) // file_size
	binary.LittleEndian.PutUint64(hdr[24:], headerSize)                              // header_size
	binary.LittleEndian.PutUint64(hdr[32:], nodeHdr)                                 // node_size
	binary.LittleEndian.PutUint64(hdr[40:], childSize)                               // child_entry_size
	binary.LittleEndian.PutUint64(hdr[48:], uint64(valueEntrySize))                  // value_entry_size
	binary.LittleEndian.PutUint64(hdr[56:], headerSize)                              // nodes_root_off
	binary.LittleEndian.PutUint64(hdr[64:], nodesLen)                                // nodes_len
	binary.LittleEndian.PutUint64(hdr[72:], uint64(len(strbuf)))                     // strings_len

	out := slices.Concat(hdr, nodes, strbuf)
	return out
}

// sampleHWDBEntries mirrors udev's 20-usb-vendor-model.hwdb: uppercase hex
// modalias patterns with a trailing '*'.
var sampleHWDBEntries = []hwdbEntry{
	{"usb:v1D6B*", "ID_VENDOR_FROM_DATABASE", "Linux Foundation"},
	{"usb:v1D6Bp0002*", "ID_MODEL_FROM_DATABASE", "2.0 root hub"},
	{"usb:v046D*", "ID_VENDOR_FROM_DATABASE", "Logitech, Inc."},
	{"usb:v05*", "ID_VENDOR_FROM_DATABASE", "Generic 05xx"}, // exercises a non-trailing '*'
}

func TestHWDBName(t *testing.T) {
	// Both the 16- and 40-byte value-entry strides must work.
	for _, ves := range []int{16, 40} {
		h, err := ParseHWDB(buildHWDB(ves, sampleHWDBEntries))
		if err != nil {
			t.Fatalf("ves=%d: ParseHWDB: %v", ves, err)
		}
		cases := []struct {
			name     string
			vid, pid uint16
			want     string
		}{
			{"vendor+product", 0x1d6b, 0x0002, "Linux Foundation 2.0 root hub"},
			{"vendor only", 0x046d, 0xc52b, "Logitech, Inc."},
			{"wildcard vendor", 0x05ac, 0x1234, "Generic 05xx"},
			{"complete miss", 0xeeee, 0xffff, ""},
		}
		for _, tc := range cases {
			if got := h.Name(tc.vid, tc.pid); got != tc.want {
				t.Errorf("ves=%d %s: Name(%#04x, %#04x) = %q, want %q", ves, tc.name, tc.vid, tc.pid, got, tc.want)
			}
		}
	}
}

func TestHWDBNil(t *testing.T) {
	var h *HWDB
	if got := h.Name(0x1d6b, 0x0002); got != "" {
		t.Errorf("nil HWDB Name = %q, want \"\"", got)
	}
}

func TestParseHWDBErrors(t *testing.T) {
	if _, err := ParseHWDB(nil); err == nil {
		t.Error("ParseHWDB(nil): want error, got nil")
	}
	if _, err := ParseHWDB(make([]byte, 80)); err == nil {
		t.Error("ParseHWDB(zeroed): want signature error, got nil")
	}
	badSizes := make([]byte, 80)
	copy(badSizes, hwdbSignature) // valid signature but all sizes zero
	if _, err := ParseHWDB(badSizes); err == nil {
		t.Error("ParseHWDB(bad sizes): want error, got nil")
	}
}

// TestHWDBTruncated checks that a valid header over truncated node data degrades
// to no match rather than panicking.
func TestHWDBTruncated(t *testing.T) {
	data := buildHWDB(16, sampleHWDBEntries)
	h, err := ParseHWDB(data[:90]) // header intact, nodes cut off
	if err != nil {
		t.Fatalf("ParseHWDB(truncated): %v", err)
	}
	if got := h.Name(0x1d6b, 0x0002); got != "" {
		t.Errorf("truncated HWDB Name = %q, want \"\"", got)
	}
}
