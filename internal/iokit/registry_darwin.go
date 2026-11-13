package iokit

import (
	"encoding/binary"
	"log/slog"
	"strings"
	"unsafe"

	"github.com/ebitengine/purego"
)

var (
	cfDictionaryCreateMutable       func(alloc uintptr, capacity int64, keyCallBacks, valueCallBacks uintptr) uintptr
	cfDictionarySetValue            func(dict, key, value uintptr)
	cfNumberCreate                  func(alloc uintptr, theType int64, valuePtr unsafe.Pointer) uintptr
	ioRegistryEntryCreateIterator   func(entry uint32, plane string, options uint32, iter *uint32) int32
	ioRegistryEntryCreateCFProperty func(entry uint32, key, allocator uintptr, options uint32) uintptr

	// devNodeKeys are the CFString keys devNodes reads.
	devNodeKeys []uintptr

	// The addresses of the CFDictionary callback structs, passed through as
	// pointers and never dereferenced.
	kCFTypeDictionaryKeyCallBacks   uintptr
	kCFTypeDictionaryValueCallBacks uintptr
)

const (
	kCFNumberSInt32Type           = 3
	kIORegistryIterateRecursively = 1
)

// registerRegistry binds the functions the registry queries use.
func registerRegistry(cf, io uintptr) error {
	purego.RegisterLibFunc(&cfDictionaryCreateMutable, cf, "CFDictionaryCreateMutable")
	purego.RegisterLibFunc(&cfDictionarySetValue, cf, "CFDictionarySetValue")
	purego.RegisterLibFunc(&cfNumberCreate, cf, "CFNumberCreate")
	purego.RegisterLibFunc(&ioRegistryEntryCreateIterator, io, "IORegistryEntryCreateIterator")
	purego.RegisterLibFunc(&ioRegistryEntryCreateCFProperty, io, "IORegistryEntryCreateCFProperty")
	for _, k := range []string{"BSD Name", "IOCalloutDevice", "IODialinDevice"} {
		devNodeKeys = append(devNodeKeys, cfStringCreateWithCString(0, k, kCFStringEncodingUTF8))
	}
	var err error
	if kCFTypeDictionaryKeyCallBacks, err = purego.Dlsym(cf, "kCFTypeDictionaryKeyCallBacks"); err != nil {
		return err
	}
	kCFTypeDictionaryValueCallBacks, err = purego.Dlsym(cf, "kCFTypeDictionaryValueCallBacks")
	return err
}

// findServiceByLocationID returns the io_service_t for the IOUSBHostDevice with
// the given locationID, or 0 if none matches. The caller must release it.
//
// The matching dictionary carries {IOPropertyMatch: {locationID: loc}}, so
// IOKit compares the property itself instead of every device being decoded
// here.
func findServiceByLocationID(loc uint32) uint32 {
	matching := ioServiceMatching("IOUSBHostDevice")
	if matching == 0 {
		return 0
	}
	props := cfDictionaryCreateMutable(0, 1, kCFTypeDictionaryKeyCallBacks, kCFTypeDictionaryValueCallBacks)
	key := cfStringCreateWithCString(0, "locationID", kCFStringEncodingUTF8)
	v := int32(loc)
	num := cfNumberCreate(0, kCFNumberSInt32Type, unsafe.Pointer(&v))
	matchKey := cfStringCreateWithCString(0, "IOPropertyMatch", kCFStringEncodingUTF8)
	cfDictionarySetValue(props, key, num)
	cfDictionarySetValue(matching, matchKey, props)
	cfRelease(key)
	cfRelease(num)
	cfRelease(matchKey)
	cfRelease(props)

	var iter uint32
	// IOServiceGetMatchingServices consumes matching.
	if ioServiceGetMatchingServices(0, matching, &iter) != kernSuccess {
		return 0
	}
	defer ioObjectRelease(iter)
	return ioIteratorNext(iter) // caller releases
}

// readConfigDescriptors returns the device's configuration descriptors, each
// wTotalLength bytes as received from the bus, read through an unopened device
// interface. It returns nil if they cannot be read.
func readConfigDescriptors(svc uint32, numConfigs int) [][]byte {
	if numConfigs <= 0 {
		return nil
	}
	iface, err := createPluginInterface(svc, cfUSBDeviceUserClient, uuidIOUSBDeviceInterface)
	if err != nil {
		slog.Debug("iokit: no device interface for config descriptors", "err", err)
		return nil
	}
	defer releaseIface(iface)
	var configs [][]byte
	for i := range numConfigs {
		var p *byte
		if kr := callIface(iface, vtGetConfigurationDescriptorPtr, uintptr(i), uintptr(unsafe.Pointer(&p))); kr != kernSuccess || p == nil {
			slog.Debug("iokit: GetConfigurationDescriptorPtr failed", "index", i, "err", ioReturnError(kr))
			return nil
		}
		total := int(binary.LittleEndian.Uint16(unsafe.Slice(p, 4)[2:]))
		if total < 4 {
			return nil
		}
		configs = append(configs, append([]byte(nil), unsafe.Slice(p, total)...))
	}
	return configs
}

// countPorts returns the number of downstream ports of a hub device or host
// controller: its AppleUSBHostPort children, or, for a hub, those of its hub
// driver.
func countPorts(entry uint32) int {
	n := 0
	eachChild(entry, kIOServicePlane, func(child uint32) {
		switch {
		case ioObjectConformsTo(child, "AppleUSBHostPort"):
			n++
		case ioObjectConformsTo(child, "IOUSBHostInterface"):
		default:
			eachChild(child, kIOServicePlane, func(gc uint32) {
				if ioObjectConformsTo(gc, "AppleUSBHostPort") {
					n++
				}
			})
		}
	})
	return n
}

// devNodes returns the device nodes published below an interface: BSD names
// (disks, network interfaces) and serial callout and dial-in devices, without
// the /dev/ prefix.
func devNodes(iface uint32) []string {
	var iter uint32
	if ioRegistryEntryCreateIterator(iface, kIOServicePlane, kIORegistryIterateRecursively, &iter) != kernSuccess {
		return nil
	}
	defer ioObjectRelease(iter)
	var nodes []string
	seen := map[string]bool{}
	for {
		e := ioIteratorNext(iter)
		if e == 0 {
			return nodes
		}
		for _, k := range devNodeKeys {
			if s := stringProperty(e, k); s != "" && !seen[s] {
				seen[s] = true
				nodes = append(nodes, strings.TrimPrefix(s, "/dev/"))
			}
		}
		ioObjectRelease(e)
	}
}

// stringProperty returns entry's string property key, or "" if it has none.
// Reading one property avoids decoding the whole, possibly large, table.
func stringProperty(entry uint32, key uintptr) string {
	v := ioRegistryEntryCreateCFProperty(entry, key, kCFAllocatorDefault, 0)
	if v == 0 {
		return ""
	}
	defer cfRelease(v)
	s, _ := cfValueToGo(v)
	str, _ := s.(string)
	return str
}

// eachChild calls fn for each of entry's children in plane. fn must not
// retain the child, which is released when fn returns.
func eachChild(entry uint32, plane string, fn func(child uint32)) {
	var iter uint32
	if ioRegistryEntryGetChildIterator(entry, plane, &iter) != kernSuccess {
		return
	}
	defer ioObjectRelease(iter)
	for {
		child := ioIteratorNext(iter)
		if child == 0 {
			return
		}
		fn(child)
		ioObjectRelease(child)
	}
}
