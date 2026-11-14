package iokit

import (
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"unsafe"

	"github.com/ebitengine/purego"
	"samuelks.com/usb/internal/usberr"
)

var (
	cfDictionaryCreateMutable       func(alloc uintptr, capacity int64, keyCallBacks, valueCallBacks uintptr) uintptr
	cfDictionarySetValue            func(dict, key, value uintptr)
	cfNumberCreate                  func(alloc uintptr, theType int64, valuePtr unsafe.Pointer) uintptr
	ioRegistryEntryCreateIterator   func(entry uint32, plane string, options uint32, iter *uint32) int32
	ioRegistryEntryCreateCFProperty func(entry uint32, key, allocator uintptr, options uint32) uintptr

	// devNodeKeys are the CFString keys devNodes reads.
	devNodeKeys []uintptr
	// portKey and addressKey are the CFString keys of a hub port's number
	// and a device's bus address.
	portKey, addressKey uintptr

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
	portKey = cfStringCreateWithCString(0, "port", kCFStringEncodingUTF8)
	addressKey = cfStringCreateWithCString(0, "USB Address", kCFStringEncodingUTF8)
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
// wTotalLength bytes, copied from IOKit's cache through an unopened device
// interface, so it does no device I/O and works for driver-owned devices. It
// returns nil if they cannot be read.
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
// controller.
func countPorts(entry uint32) int {
	n := 0
	eachPort(entry, func(uint32) { n++ })
	return n
}

// eachPort calls fn for each downstream port of a hub device or host
// controller: its AppleUSBHostPort children, or, for a hub, those of its hub
// driver. fn must not retain the port.
func eachPort(entry uint32, fn func(port uint32)) {
	eachChild(entry, kIOServicePlane, func(child uint32) {
		switch {
		case ioObjectConformsTo(child, "AppleUSBHostPort"):
			fn(child)
		case ioObjectConformsTo(child, "IOUSBHostInterface"):
		default:
			eachChild(child, kIOServicePlane, func(gc uint32) {
				if ioObjectConformsTo(gc, "AppleUSBHostPort") {
					fn(gc)
				}
			})
		}
	})
}

// HubPorts returns, for each downstream port of the hub, by port number - 1,
// the address of the device attached to it, or 0 for an empty port. It fails
// for a device that is not a hub.
func (d *Device) HubPorts() ([]uint8, error) {
	svc := findServiceByLocationID(d.loc)
	if svc == 0 {
		return nil, fmt.Errorf("iokit: no USB device with locationID %#x: %w", d.loc, usberr.ErrNoDevice)
	}
	defer ioObjectRelease(svc)
	addrs := map[int]uint8{} // by port number
	n := 0
	eachPort(svc, func(port uint32) {
		n++
		num := n // a port without a number property counts in order
		if b, ok := copyProperty(port, portKey).([]byte); ok && len(b) >= 4 {
			num = int(binary.LittleEndian.Uint32(b))
		}
		var addr uint8
		eachChild(port, kIOServicePlane, func(dev uint32) {
			if ioObjectConformsTo(dev, "IOUSBHostDevice") {
				if a, ok := copyProperty(dev, addressKey).(int64); ok {
					addr = uint8(a)
				}
			}
		})
		addrs[num] = addr
	})
	if n == 0 {
		return nil, errors.New("iokit: device is not a hub")
	}
	ports := make([]uint8, max(n, slices.Max(slices.Collect(maps.Keys(addrs)))))
	for num, addr := range addrs {
		if num >= 1 {
			ports[num-1] = addr
		}
	}
	return ports, nil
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
func stringProperty(entry uint32, key uintptr) string {
	str, _ := copyProperty(entry, key).(string)
	return str
}

// copyProperty returns entry's property key decoded, or nil. Reading one
// property avoids decoding the whole, possibly large, table.
func copyProperty(entry uint32, key uintptr) any {
	v := ioRegistryEntryCreateCFProperty(entry, key, kCFAllocatorDefault, 0)
	if v == 0 {
		return nil
	}
	defer cfRelease(v)
	val, _ := cfValueToGo(v)
	return val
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
