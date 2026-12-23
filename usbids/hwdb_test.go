package usbids

import (
	"bytes"
	"encoding/binary"
	"slices"
	"testing"
	"time"
)

// hwdbEntry is a (glob pattern, key, value) triple inserted into a test
// database. file, line, and priority fill the v2 provenance fields when the
// value-entry stride has room for them.
type hwdbEntry struct {
	pattern, key, value string
	file                string
	line                uint32
	priority            uint16
}

// rnode is a radix-trie node used by buildHWDB. prefix is the full edge label from
// the parent, empty only for the root, and children branch on distinct first
// bytes. Compression makes prefixes multi-byte and lands a pattern's trailing '*'
// inside a prefix, so serializing this tree exercises the reader's prefix and
// wildcard-in-prefix paths the way a real hwdb.bin does.
type rnode struct {
	prefix   string
	children []*rnode
	values   []hwdbEntry
}

func commonPrefix(a, b string) int {
	n := min(len(a), len(b))
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	return i
}

func (n *rnode) insert(key string, vals []hwdbEntry) {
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
// stride: 16 for the v1 layout, 32 for v2, or larger for a future layout with
// trailing fields. The layout is an 80-byte header, the nodes, then the
// strings, with all offsets absolute.
func buildHWDB(valueEntrySize int, entries []hwdbEntry) []byte {
	const (
		headerSize = 80
		nodeHdr    = 24
		childSize  = 16
	)

	root := &rnode{}
	for _, e := range entries {
		root.insert(e.pattern, []hwdbEntry{e})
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
		for _, e := range n.values {
			// Real hwdb stores keys with a leading-space prefix.
			binary.LittleEndian.PutUint64(nodes[p:], intern(" "+e.key))
			binary.LittleEndian.PutUint64(nodes[p+8:], intern(e.value))
			if valueEntrySize >= hwdbValueEntry2Size {
				binary.LittleEndian.PutUint64(nodes[p+16:], intern(e.file))
				binary.LittleEndian.PutUint32(nodes[p+24:], e.line)
				binary.LittleEndian.PutUint16(nodes[p+28:], e.priority)
			}
			p += uint64(valueEntrySize) // any further trailing fields stay zero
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
	{pattern: "usb:v1D6B*", key: "ID_VENDOR_FROM_DATABASE", value: "Linux Foundation"},
	{pattern: "usb:v1D6Bp0002*", key: "ID_MODEL_FROM_DATABASE", value: "2.0 root hub"},
	{pattern: "usb:v046D*", key: "ID_VENDOR_FROM_DATABASE", value: "Logitech, Inc."},
	{pattern: "usb:v05*", key: "ID_VENDOR_FROM_DATABASE", value: "Generic 05xx"}, // exercises a non-trailing '*'
}

func TestHWDBName(t *testing.T) {
	// The v1 (16), v2 (32), and a larger future value-entry stride must work.
	for _, ves := range []int{16, 32, 40} {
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

// TestHWDBVendorProduct checks the separate vendor and product lookups.
func TestHWDBVendorProduct(t *testing.T) {
	h, err := ParseHWDB(buildHWDB(32, sampleHWDBEntries))
	if err != nil {
		t.Fatal(err)
	}
	if got := h.Vendor(0x1d6b); got != "Linux Foundation" {
		t.Errorf("Vendor = %q, want Linux Foundation", got)
	}
	if got := h.Product(0x1d6b, 0x0002); got != "2.0 root hub" {
		t.Errorf("Product = %q, want 2.0 root hub", got)
	}
	if got := h.Product(0x046d, 0xc52b); got != "" {
		t.Errorf("Product of an unknown model = %q, want \"\"", got)
	}
	var nilH *HWDB
	if nilH.Vendor(1) != "" || nilH.Product(1, 2) != "" {
		t.Error("nil HWDB lookups must return \"\"")
	}
}

// TestHWDBFilePriority checks that a duplicate key keeps the value with the
// higher file priority, then the later line, as sd-hwdb does, regardless of
// which pattern matched last. With priority 0 the filename offset orders them.
func TestHWDBFilePriority(t *testing.T) {
	const key = "ID_VENDOR_FROM_DATABASE"
	cases := []struct {
		name    string
		entries []hwdbEntry
		want    string
	}{
		{
			// The more specific pattern matches last but has the lower priority.
			"priority beats match order",
			[]hwdbEntry{
				{pattern: "usb:v1D6B*", key: key, value: "local override", file: "b", line: 1, priority: 20},
				{pattern: "usb:v1D6Bp*", key: key, value: "vendor db", file: "a", line: 9, priority: 10},
			},
			"local override",
		},
		{
			"equal priority, later line wins",
			[]hwdbEntry{
				{pattern: "usb:v1D6B*", key: key, value: "line 9", file: "a", line: 9, priority: 10},
				{pattern: "usb:v1D6Bp*", key: key, value: "line 3", file: "a", line: 3, priority: 10},
			},
			"line 9",
		},
		{
			// Without priorities, the file with the higher string offset wins,
			// even though the other pattern matches later. The builder interns ""
			// first, so it has the lowest offset of any filename.
			"no priority, filename offset orders",
			[]hwdbEntry{
				{pattern: "usb:v1D6B*", key: key, value: "higher offset", file: "later.hwdb", line: 1},
				{pattern: "usb:v1D6Bp*", key: key, value: "lowest offset", file: "", line: 1},
			},
			"higher offset",
		},
	}
	for _, tc := range cases {
		h, err := ParseHWDB(buildHWDB(32, tc.entries))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := h.Lookup("usb:v1D6Bp0002")[key]; got != tc.want {
			t.Errorf("%s: %s = %q, want %q", tc.name, key, got, tc.want)
		}
	}
}

// sharedSubtreeHWDB builds a crafted image in which both child edges of every
// node point at the same next node, so a glob walk has 2^depth paths. The last
// node has the given number of values, all sharing one string of valueLen bytes.
func sharedSubtreeHWDB(depth, values, valueLen int) []byte {
	const (
		headerSize = 80
		nodeHdr    = 24
		childSize  = 16
		valueSize  = 16
	)
	// Node 0 is the root, with one '*' edge to node 1. Nodes 1..depth-1 each
	// have two edges to the next node.
	nodeSize := func(i int) int {
		switch {
		case i == 0:
			return nodeHdr + childSize
		case i < depth:
			return nodeHdr + 2*childSize
		default:
			return nodeHdr + values*valueSize
		}
	}
	offs := make([]uint64, depth+1)
	cursor := uint64(headerSize)
	for i := range offs {
		offs[i] = cursor
		cursor += uint64(nodeSize(i))
	}
	const key = " ID_VENDOR_FROM_DATABASE"
	emptyOff := cursor
	keyOff := emptyOff + 1
	valOff := keyOff + uint64(len(key)) + 1
	data := slices.Concat(make([]byte, cursor+1), []byte(key), []byte{0}, bytes.Repeat([]byte{'x'}, valueLen), []byte{0})

	copy(data, hwdbSignature)
	binary.LittleEndian.PutUint64(data[32:], nodeHdr)
	binary.LittleEndian.PutUint64(data[40:], childSize)
	binary.LittleEndian.PutUint64(data[48:], valueSize)
	binary.LittleEndian.PutUint64(data[56:], headerSize)
	for i, off := range offs {
		binary.LittleEndian.PutUint64(data[off:], emptyOff)
		p := off + nodeHdr
		switch {
		case i == 0:
			data[off+8] = 1
			data[p] = '*'
			binary.LittleEndian.PutUint64(data[p+8:], offs[1])
		case i < depth:
			data[off+8] = 2
			for j, c := range []byte{'*', '?'} {
				e := p + uint64(j)*childSize
				data[e] = c
				binary.LittleEndian.PutUint64(data[e+8:], offs[i+1])
			}
		default:
			binary.LittleEndian.PutUint64(data[off+16:], uint64(values))
			for v := range uint64(values) {
				binary.LittleEndian.PutUint64(data[p+v*valueSize:], keyOff)
				binary.LittleEndian.PutUint64(data[p+v*valueSize+8:], valOff)
			}
		}
	}
	return data
}

// TestHWDBQueryBudget checks that the per-query budget cuts off lookups in
// crafted files that would otherwise repeat work exponentially.
func TestHWDBQueryBudget(t *testing.T) {
	for _, tt := range []struct {
		name                    string
		depth, values, valueLen int
	}{
		{"nodes", 64, 1, 4},
		{"values", 16, 1024, 4},
		{"strings", 16, 16, 1 << 16},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, err := ParseHWDB(sharedSubtreeHWDB(tt.depth, tt.values, tt.valueLen))
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			h.Lookup("usb:v1D6Bp0002d0510")
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Errorf("Lookup took %v", elapsed)
			}
		})
	}
}
