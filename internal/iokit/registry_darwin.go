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

	ioreg "samuelks.com/iokit"
	"samuelks.com/usb/internal/usberr"
)

// devNodeKeys are the properties devNodes reads.
var devNodeKeys = []string{"BSD Name", "IOCalloutDevice", "IODialinDevice"}

// registryAttempts bounds how often a registry walk is restarted because the
// registry changed.
const registryAttempts = 5

// retryRegistry calls read again while it fails because the registry changed.
func retryRegistry[T any](read func() (T, error)) (T, error) {
	var v T
	var err error
	for range registryAttempts {
		if v, err = read(); !errors.Is(err, ioreg.ErrIteratorInvalid) {
			break
		}
	}
	return v, err
}

// findServiceByLocationID returns the IOUSBHostDevice with the given locationID,
// or 0 if none matches. The caller must release it.
//
// IOKit compares the locationID itself, through IOPropertyMatch, instead of
// every device being decoded here.
func findServiceByLocationID(loc uint32) ioreg.Object {
	svcs, err := retryRegistry(func() ([]ioreg.Object, error) {
		return ioreg.MatchingServices("IOUSBHostDevice", map[string]any{"locationID": int32(loc)})
	})
	if err != nil {
		slog.Debug("iokit: finding a device by locationID failed", "locationID", loc, "err", err)
		return 0
	}
	if len(svcs) == 0 {
		return 0
	}
	for _, s := range svcs[1:] {
		s.Release()
	}
	return svcs[0]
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
func countPorts(entry ioreg.Object) (int, error) {
	n := 0
	err := eachPort(entry, func(ioreg.Object) error {
		n++
		return nil
	})
	return n, err
}

// eachPort calls fn for each downstream port of a hub device or host
// controller: its AppleUSBHostPort children, or, for a hub, those of its hub
// driver. It stops at the first error from fn. fn must not retain the port.
func eachPort(entry ioreg.Object, fn func(port ioreg.Object) error) error {
	for child, err := range entry.Children(ioreg.PlaneService) {
		if err != nil {
			return err
		}
		switch {
		case child.ConformsTo("AppleUSBHostPort"):
			if err := fn(child); err != nil {
				return err
			}
		case child.ConformsTo("IOUSBHostInterface"):
		default:
			for gc, err := range child.Children(ioreg.PlaneService) {
				if err != nil {
					return err
				}
				if gc.ConformsTo("AppleUSBHostPort") {
					if err := fn(gc); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// HubPorts returns, for each downstream port of the hub, by port number - 1,
// the address of the device attached to it, or 0 for an empty port. It fails
// for a device that is not a hub.
func (d *Device) HubPorts() ([]uint8, error) {
	svc := findServiceByLocationID(d.loc)
	if svc == 0 {
		return nil, fmt.Errorf("iokit: no USB device with locationID %#x: %w", d.loc, usberr.ErrNoDevice)
	}
	defer svc.Release()
	return retryRegistry(func() ([]uint8, error) { return hubPorts(svc) })
}

func hubPorts(hub ioreg.Object) ([]uint8, error) {
	addrs := map[int]uint8{} // by port number
	n := 0
	err := eachPort(hub, func(port ioreg.Object) error {
		n++
		num := n // a port without a number property counts in order
		if b, ok := port.Property("port").([]byte); ok && len(b) >= 4 {
			num = int(binary.LittleEndian.Uint32(b))
		}
		var addr uint8
		for dev, err := range port.Children(ioreg.PlaneService) {
			if err != nil {
				return err
			}
			if dev.ConformsTo("IOUSBHostDevice") {
				if a, ok := dev.IntProperty("USB Address"); ok {
					addr = uint8(a)
				}
			}
		}
		addrs[num] = addr
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("iokit: read hub ports: %w", err)
	}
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
func devNodes(iface ioreg.Object) ([]string, error) {
	var nodes []string
	seen := map[string]bool{}
	for e, err := range iface.Descendants(ioreg.PlaneService) {
		if err != nil {
			return nil, err
		}
		for _, k := range devNodeKeys {
			if s := e.StringProperty(k); s != "" && !seen[s] {
				seen[s] = true
				nodes = append(nodes, strings.TrimPrefix(s, "/dev/"))
			}
		}
	}
	return nodes, nil
}
