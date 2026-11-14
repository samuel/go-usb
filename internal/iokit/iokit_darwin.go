package iokit

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// Node is one entry in the enumerated IOUSB registry tree, either a host
// controller, which is a root, or an IOUSBHostDevice. Properties holds its
// decoded IORegistry properties; Children holds nested device subtrees.
type Node struct {
	Properties   map[string]any
	Interfaces   []InterfaceNode
	Children     []*Node
	ClassName    string
	IsController bool
	// ConfigDescriptors holds each configuration descriptor, by index, copied
	// from IOKit's cache (no device I/O). It is nil for a controller or when
	// unreadable.
	ConfigDescriptors [][]byte
	// NumPorts is the number of downstream ports, 0 for a device that is not
	// a hub.
	NumPorts int
}

// InterfaceNode is an IOUSBHostInterface of a device's active configuration.
type InterfaceNode struct {
	Properties map[string]any
	// DevNodes lists the device nodes published below the interface, without
	// the /dev/ prefix, such as "disk4" or "cu.usbmodem1101".
	DevNodes []string
}

var (
	ioRegistryGetRootEntry            func(mainPort uint32) uint32
	ioIteratorNext                    func(iter uint32) uint32
	ioObjectRelease                   func(obj uint32) int32
	ioObjectConformsTo                func(obj uint32, className string) bool
	ioObjectCopyClass                 func(obj uint32) uintptr
	ioRegistryEntryCreateCFProperties func(entry uint32, props *uintptr, allocator uintptr, options uint32) int32
	ioRegistryEntryGetChildIterator   func(entry uint32, plane string, iter *uint32) int32

	// IOUSBLib device I/O bindings.
	ioServiceMatching              func(name string) uintptr
	ioServiceGetMatchingServices   func(mainPort uint32, matching uintptr, iter *uint32) int32
	ioCreatePlugInInterface        func(service uint32, pluginType, interfaceType uintptr, theInterface *unsafe.Pointer, score *int32) int32
	cfUUIDGetConstantUUIDWithBytes func(alloc uintptr, b0, b1, b2, b3, b4, b5, b6, b7, b8, b9, b10, b11, b12, b13, b14, b15 uint8) uintptr
)

// kIOUSBPlane is the IORegistry plane mirroring the USB topology, the same plane
// "ioreg -p IOUSB" walks.
const kIOUSBPlane = "IOUSB"

// kIOServicePlane is the IORegistry plane of provider-client attachments. A
// device's interfaces appear only here, not in the IOUSB plane.
const kIOServicePlane = "IOService"

var (
	loadOnce sync.Once
	loadErr  error
)

func load() error {
	loadOnce.Do(func() {
		cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			loadErr = fmt.Errorf("iokit: load CoreFoundation: %w", err)
			return
		}
		io, err := purego.Dlopen("/System/Library/Frameworks/IOKit.framework/IOKit", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			loadErr = fmt.Errorf("iokit: load IOKit: %w", err)
			return
		}
		registerCoreFoundation(cf)
		purego.RegisterLibFunc(&ioRegistryGetRootEntry, io, "IORegistryGetRootEntry")
		purego.RegisterLibFunc(&ioIteratorNext, io, "IOIteratorNext")
		purego.RegisterLibFunc(&ioObjectRelease, io, "IOObjectRelease")
		purego.RegisterLibFunc(&ioObjectConformsTo, io, "IOObjectConformsTo")
		purego.RegisterLibFunc(&ioObjectCopyClass, io, "IOObjectCopyClass")
		purego.RegisterLibFunc(&ioRegistryEntryCreateCFProperties, io, "IORegistryEntryCreateCFProperties")
		purego.RegisterLibFunc(&ioRegistryEntryGetChildIterator, io, "IORegistryEntryGetChildIterator")
		purego.RegisterLibFunc(&ioServiceMatching, io, "IOServiceMatching")
		purego.RegisterLibFunc(&ioServiceGetMatchingServices, io, "IOServiceGetMatchingServices")
		purego.RegisterLibFunc(&ioCreatePlugInInterface, io, "IOCreatePlugInInterfaceForService")
		purego.RegisterLibFunc(&cfUUIDGetConstantUUIDWithBytes, cf, "CFUUIDGetConstantUUIDWithBytes")
		initUUIDs()
		registerHotplug(io)
		registerCapture(io)
		if loadErr = registerAsync(cf); loadErr != nil {
			return
		}
		// After registerAsync, which binds the CFString constructor.
		if err := registerRegistry(cf, io); err != nil {
			loadErr = fmt.Errorf("iokit: %w", err)
		}
	})
	return loadErr
}

// Enumerate returns one Node per USB host controller, each with its device
// subtree. The result is plain Go data; no IOKit objects are retained.
//
// The roots are the IOUSB-plane children of the registry root. They are not
// matched by class name: the concrete controller classes are platform-specific,
// such as AppleT8112USBXHCI, and IOUSBHostController is not itself a matchable
// provider class.
func Enumerate() ([]*Node, error) {
	if err := load(); err != nil {
		return nil, err
	}

	root := ioRegistryGetRootEntry(kIOMainPortDefault)
	if root == 0 {
		return nil, errors.New("iokit: IORegistryGetRootEntry returned null")
	}
	defer ioObjectRelease(root)

	var iter uint32
	if kr := ioRegistryEntryGetChildIterator(root, kIOUSBPlane, &iter); kr != kernSuccess {
		return nil, fmt.Errorf("iokit: IORegistryEntryGetChildIterator(root, IOUSB) failed: kern_return_t %#x", uint32(kr))
	}
	defer ioObjectRelease(iter)

	var roots []*Node
	for {
		ctrl := ioIteratorNext(iter)
		if ctrl == 0 {
			break
		}
		roots = append(roots, &Node{
			Properties:   propsOf(ctrl),
			ClassName:    classOf(ctrl),
			IsController: true,
			Children:     walkDevices(ctrl),
			NumPorts:     countPorts(ctrl),
		})
		ioObjectRelease(ctrl)
	}
	return roots, nil
}

// walkDevices returns the IOUSBHostDevice subtrees among parent's IOUSB-plane
// children.
func walkDevices(parent uint32) []*Node {
	var iter uint32
	if ioRegistryEntryGetChildIterator(parent, kIOUSBPlane, &iter) != kernSuccess {
		return nil
	}
	defer ioObjectRelease(iter)

	var devs []*Node
	for {
		child := ioIteratorNext(iter)
		if child == 0 {
			break
		}
		if ioObjectConformsTo(child, "IOUSBHostDevice") {
			props := propsOf(child)
			numConfigs, _ := props["bNumConfigurations"].(int64)
			devs = append(devs, &Node{
				Properties:        props,
				ClassName:         classOf(child),
				Interfaces:        collectInterfaces(child),
				Children:          walkDevices(child),
				ConfigDescriptors: readConfigDescriptors(child, int(numConfigs)),
				NumPorts:          countPorts(child),
			})
		}
		ioObjectRelease(child)
	}
	return devs
}

// collectInterfaces returns dev's IOUSBHostInterface children.
func collectInterfaces(dev uint32) []InterfaceNode {
	var ifaces []InterfaceNode
	eachChild(dev, kIOServicePlane, func(child uint32) {
		if ioObjectConformsTo(child, "IOUSBHostInterface") {
			ifaces = append(ifaces, InterfaceNode{Properties: propsOf(child), DevNodes: devNodes(child)})
		}
	})
	return ifaces
}

// propsOf reads and decodes an entry's IORegistry properties.
func propsOf(entry uint32) map[string]any {
	var dict uintptr
	if ioRegistryEntryCreateCFProperties(entry, &dict, kCFAllocatorDefault, 0) != kernSuccess || dict == 0 {
		return map[string]any{}
	}
	defer cfRelease(dict)
	return cfDictToMap(dict)
}

// classOf returns an entry's IOKit class name.
func classOf(entry uint32) string {
	cls := ioObjectCopyClass(entry)
	if cls == 0 {
		return ""
	}
	defer cfRelease(cls)
	return cfStringToGo(cls)
}
