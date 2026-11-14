// Package iokit is the macOS backend for the usb package. It uses purego to call
// CoreFoundation and IOKit at runtime, keeping the build cgo-free.
//
// Enumerate walks the IOUSB registry plane for the device topology, and the
// IOService plane for interfaces and ports, and returns the device tree as plain
// Go values. Device and Interface reach IOUSBLib through its CFPlugIn interfaces
// for device I/O, with asynchronous completions delivered on a CFRunLoop running
// on a dedicated OS thread.
package iokit

import (
	"bytes"
	"unsafe"

	"github.com/ebitengine/purego"
)

// CoreFoundation, IOKit, and Mach constants.
const (
	kCFNumberSInt64Type         = 4
	kCFStringEncodingUTF8       = 0x08000100
	kCFAllocatorDefault         = 0 // a NULL allocator means the default one
	kIOMainPortDefault          = 0 // MACH_PORT_NULL means the default main port
	kernSuccess           int32 = 0
)

var (
	cfRelease                    func(cf uintptr)
	cfGetTypeID                  func(cf uintptr) uint64
	cfNumberGetTypeID            func() uint64
	cfStringGetTypeID            func() uint64
	cfDataGetTypeID              func() uint64
	cfBooleanGetTypeID           func() uint64
	cfNumberGetValue             func(num uintptr, theType int32, valuePtr unsafe.Pointer) bool
	cfBooleanGetValue            func(b uintptr) bool
	cfStringGetCString           func(s uintptr, buf *byte, bufSize int64, encoding uint32) bool
	cfStringGetCStringPtr        func(s uintptr, encoding uint32) *byte
	cfStringGetLength            func(s uintptr) int64
	cfStringGetMaxSize           func(length int64, encoding uint32) int64
	cfDataGetLength              func(d uintptr) int64
	cfDataGetBytePtr             func(d uintptr) *byte
	cfDictionaryGetCount         func(d uintptr) int64
	cfDictionaryGetKeysAndValues func(d uintptr, keys *uintptr, values *uintptr)
)

func registerCoreFoundation(lib uintptr) {
	purego.RegisterLibFunc(&cfRelease, lib, "CFRelease")
	purego.RegisterLibFunc(&cfGetTypeID, lib, "CFGetTypeID")
	purego.RegisterLibFunc(&cfNumberGetTypeID, lib, "CFNumberGetTypeID")
	purego.RegisterLibFunc(&cfStringGetTypeID, lib, "CFStringGetTypeID")
	purego.RegisterLibFunc(&cfDataGetTypeID, lib, "CFDataGetTypeID")
	purego.RegisterLibFunc(&cfBooleanGetTypeID, lib, "CFBooleanGetTypeID")
	purego.RegisterLibFunc(&cfNumberGetValue, lib, "CFNumberGetValue")
	purego.RegisterLibFunc(&cfBooleanGetValue, lib, "CFBooleanGetValue")
	purego.RegisterLibFunc(&cfStringGetCString, lib, "CFStringGetCString")
	purego.RegisterLibFunc(&cfStringGetCStringPtr, lib, "CFStringGetCStringPtr")
	purego.RegisterLibFunc(&cfStringGetLength, lib, "CFStringGetLength")
	purego.RegisterLibFunc(&cfStringGetMaxSize, lib, "CFStringGetMaximumSizeForEncoding")
	purego.RegisterLibFunc(&cfDataGetLength, lib, "CFDataGetLength")
	purego.RegisterLibFunc(&cfDataGetBytePtr, lib, "CFDataGetBytePtr")
	purego.RegisterLibFunc(&cfDictionaryGetCount, lib, "CFDictionaryGetCount")
	purego.RegisterLibFunc(&cfDictionaryGetKeysAndValues, lib, "CFDictionaryGetKeysAndValues")
}

// cfStringToGo copies a CFStringRef into a Go string, returning "" for a null ref
// or on conversion failure.
func cfStringToGo(s uintptr) string {
	if s == 0 {
		return ""
	}
	// The fast path returns the string's internal UTF-8 storage when it has
	// one. That memory belongs to s, so it is copied out.
	if p := cfStringGetCStringPtr(s, kCFStringEncodingUTF8); p != nil {
		return cStringToGo(p)
	}
	// Otherwise copy into a buffer sized for the worst-case UTF-8 encoding,
	// plus the terminating NUL.
	size := cfStringGetMaxSize(cfStringGetLength(s), kCFStringEncodingUTF8) + 1
	if size <= 1 {
		return ""
	}
	buf := make([]byte, size)
	if !cfStringGetCString(s, &buf[0], size, kCFStringEncodingUTF8) {
		return ""
	}
	if i := bytes.IndexByte(buf, 0); i >= 0 {
		buf = buf[:i]
	}
	return string(buf)
}

// cStringToGo copies a NUL-terminated C string into a Go string.
func cStringToGo(p *byte) string {
	n := 0
	for *(*byte)(unsafe.Add(unsafe.Pointer(p), n)) != 0 {
		n++
	}
	return string(unsafe.Slice(p, n))
}

// cfValueToGo decodes a CFTypeRef into an int64, string, []byte or bool. It
// reports false for any other type, such as a container.
func cfValueToGo(v uintptr) (any, bool) {
	if v == 0 {
		return nil, false
	}
	switch cfGetTypeID(v) {
	case cfNumberGetTypeID():
		var n int64
		if cfNumberGetValue(v, kCFNumberSInt64Type, unsafe.Pointer(&n)) {
			return n, true
		}
	case cfStringGetTypeID():
		return cfStringToGo(v), true
	case cfBooleanGetTypeID():
		return cfBooleanGetValue(v), true
	case cfDataGetTypeID():
		n := cfDataGetLength(v)
		if n <= 0 {
			return []byte{}, true
		}
		p := cfDataGetBytePtr(v)
		if p == nil {
			return []byte{}, true
		}
		return append([]byte(nil), unsafe.Slice(p, n)...), true
	}
	return nil, false
}

// cfDictToMap converts a CFDictionaryRef keyed by CFStrings to a Go map, dropping
// keys whose value type cfValueToGo does not decode.
func cfDictToMap(dict uintptr) map[string]any {
	if dict == 0 {
		return map[string]any{}
	}
	n := cfDictionaryGetCount(dict)
	if n <= 0 {
		return map[string]any{}
	}
	keys := make([]uintptr, n)
	vals := make([]uintptr, n)
	cfDictionaryGetKeysAndValues(dict, &keys[0], &vals[0])
	m := make(map[string]any, n)
	for i := range n {
		k := cfStringToGo(keys[i])
		if k == "" {
			continue
		}
		if v, ok := cfValueToGo(vals[i]); ok {
			m[k] = v
		}
	}
	return m
}
