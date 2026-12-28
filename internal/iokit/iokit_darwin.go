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
	"fmt"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	ioreg "samuelks.com/iokit"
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

// Mach and CoreFoundation constants.
const (
	kCFAllocatorDefault         = 0 // a NULL allocator means the default one
	kIOMainPortDefault          = 0 // MACH_PORT_NULL means the default main port
	kernSuccess           int32 = 0
	kCFStringEncodingUTF8       = ioreg.CFStringEncodingUTF8
)

// IOUSBLib device I/O bindings.
var (
	ioCreatePlugInInterface        func(service uint32, pluginType, interfaceType uintptr, theInterface *unsafe.Pointer, score *int32) int32
	cfUUIDGetConstantUUIDWithBytes func(alloc uintptr, b0, b1, b2, b3, b4, b5, b6, b7, b8, b9, b10, b11, b12, b13, b14, b15 uint8) uintptr
)

var (
	loadOnce sync.Once
	loadErr  error
)

// load loads CoreFoundation and IOKit through samuelks.com/iokit and binds the USB-specific
// functions.
func load() error {
	loadOnce.Do(func() {
		if loadErr = ioreg.Load(); loadErr != nil {
			return
		}
		cf, io := ioreg.CoreFoundation(), ioreg.IOKit()
		purego.RegisterLibFunc(&ioCreatePlugInInterface, io, "IOCreatePlugInInterfaceForService")
		purego.RegisterLibFunc(&cfUUIDGetConstantUUIDWithBytes, cf, "CFUUIDGetConstantUUIDWithBytes")
		initUUIDs()
		registerHotplug(io)
		registerCapture(io)
		loadErr = registerAsync(cf)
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

	root, err := ioreg.RootEntry()
	if err != nil {
		return nil, err
	}
	defer root.Release()

	// The plane doesn't exist on a machine without USB, such as some VMs.
	if planes, ok := root.Property("IORegistryPlanes").(map[string]any); ok && planes[ioreg.PlaneUSB] == nil {
		return nil, nil
	}
	roots, err := retryRegistry(func() ([]*Node, error) { return walkControllers(root) })
	if err != nil {
		return nil, fmt.Errorf("iokit: enumerate: %w", err)
	}
	return roots, nil
}

// walkControllers returns the host controllers below the registry root.
func walkControllers(root ioreg.Object) ([]*Node, error) {
	var roots []*Node
	for ctrl, err := range root.Children(ioreg.PlaneUSB) {
		if err != nil {
			return nil, err
		}
		children, err := walkDevices(ctrl)
		if err != nil {
			return nil, err
		}
		numPorts, err := countPorts(ctrl)
		if err != nil {
			return nil, err
		}
		roots = append(roots, &Node{
			Properties:   ctrl.Properties(),
			ClassName:    ctrl.Class(),
			IsController: true,
			Children:     children,
			NumPorts:     numPorts,
		})
	}
	return roots, nil
}

// walkDevices returns the IOUSBHostDevice subtrees among parent's IOUSB-plane
// children.
func walkDevices(parent ioreg.Object) ([]*Node, error) {
	var devs []*Node
	for child, err := range parent.Children(ioreg.PlaneUSB) {
		if err != nil {
			return nil, err
		}
		if !child.ConformsTo("IOUSBHostDevice") {
			continue
		}
		interfaces, err := collectInterfaces(child)
		if err != nil {
			return nil, err
		}
		children, err := walkDevices(child)
		if err != nil {
			return nil, err
		}
		numPorts, err := countPorts(child)
		if err != nil {
			return nil, err
		}
		props := child.Properties()
		numConfigs, _ := props["bNumConfigurations"].(int64)
		devs = append(devs, &Node{
			Properties:        props,
			ClassName:         child.Class(),
			Interfaces:        interfaces,
			Children:          children,
			ConfigDescriptors: readConfigDescriptors(uint32(child), int(numConfigs)),
			NumPorts:          numPorts,
		})
	}
	return devs, nil
}

// collectInterfaces returns dev's IOUSBHostInterface children.
func collectInterfaces(dev ioreg.Object) ([]InterfaceNode, error) {
	var ifaces []InterfaceNode
	for child, err := range dev.Children(ioreg.PlaneService) {
		if err != nil {
			return nil, err
		}
		if child.ConformsTo("IOUSBHostInterface") {
			nodes, err := devNodes(child)
			if err != nil {
				return nil, err
			}
			ifaces = append(ifaces, InterfaceNode{Properties: child.Properties(), DevNodes: nodes})
		}
	}
	return ifaces, nil
}
