package usb

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"samuelks.com/usb/internal/ugen"
)

// ugenNode is what the kernel reports about one device, the input to
// buildDevices.
type ugenNode struct {
	path       string
	info       ugen.DeviceInfo
	device     []byte   // device descriptor
	configs    [][]byte // configuration descriptors, by index
	interfaces []ugenInterface
	numPorts   int    // of a hub
	controller string // a root hub's host controller, such as "xhci0"
}

// ugenInterface is an interface of the active configuration, in descriptor
// order.
type ugenInterface struct {
	altIndex uint8
	driver   string
	devNodes []string
}

// enumerateDevices queries every ugen device node. The kernel answers from its
// own copies, apart from the descriptors of a hub and of inactive
// configurations.
func enumerateDevices(ctx context.Context) ([]*Device, error) {
	paths, err := ugen.Nodes()
	if err != nil {
		return nil, fmt.Errorf("usb: list device nodes: %w", err)
	}
	var nodes []*ugenNode
	var denied error
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, err := readNode(path)
		switch {
		case err == nil:
			nodes = append(nodes, n)
		case errors.Is(err, ErrNoDevice): // unplugged since the listing
		case errors.Is(err, ErrAccess):
			denied = fmt.Errorf("usb: open %s: %w", path, err)
			slog.Debug("usb: skipping device", "path", path, "err", err)
		default:
			slog.Warn("usb: skipping device", "path", path, "err", err)
		}
	}
	if len(nodes) == 0 && denied != nil {
		return nil, denied
	}
	setDevNodes(nodes)
	return buildDevices(nodes), nil
}

// readNode collects a device's information. Only a failure to open the device
// or read its basic information is an error.
func readNode(path string) (*ugenNode, error) {
	d, err := ugen.Open(path, true)
	if err != nil {
		return nil, err
	}
	defer d.Close() //nolint:errcheck // only read from

	n := &ugenNode{path: path}
	if n.info, err = d.Info(); err != nil {
		return nil, err
	}
	if n.device, err = d.DeviceDescriptor(); err != nil {
		return nil, err
	}
	for i := range n.device[17] { // bNumConfigurations
		c, err := d.ConfigDescriptor(i)
		if err != nil {
			slog.Warn("usb: failed to read configuration descriptor", "path", path, "index", i, "err", err)
			break
		}
		n.configs = append(n.configs, c)
	}
	// Interface indexes are contiguous, and the first one past the end fails.
	for i := range uint8(maxInterfaces) {
		driver, err := d.InterfaceDriver(i)
		if err != nil {
			break
		}
		alt, err := d.AltSetting(i)
		if err != nil {
			break
		}
		n.interfaces = append(n.interfaces, ugenInterface{altIndex: alt, driver: driver})
	}
	if n.info.Class == classHub {
		if n.numPorts, err = hubNumPorts(d.Request, n.info.Speed); err != nil {
			slog.Debug("usb: failed to read hub descriptor", "path", path, "err", err)
		}
	}
	if n.info.HubIndex == 0 {
		n.controller = ugen.ControllerDriver(int(n.info.Bus))
	}
	return n, nil
}

// maxInterfaces is the most interfaces the kernel supports on a device.
const maxInterfaces = 32

// Hub descriptor types, for hubs up to high speed and for SuperSpeed ones.
const (
	descTypeHub           = 0x29
	descTypeSuperSpeedHub = 0x2a
)

// hubNumPorts reads a hub's port count from its hub descriptor.
func hubNumPorts(request func(requestType, request byte, value, index uint16, data []byte) (int, error), speed uint8) (int, error) {
	typ := uint16(descTypeHub)
	if speed >= ugen.SpeedSuper {
		typ = descTypeSuperSpeedHub
	}
	const (
		getHubDescriptor = 0x06
		classDeviceIn    = 0xa0
	)
	buf := make([]byte, 8)
	n, err := request(classDeviceIn, getHubDescriptor, typ<<8, 0, buf)
	if err != nil {
		return 0, err
	}
	if n < 3 {
		return 0, fmt.Errorf("usb: short hub descriptor: %d bytes", n)
	}
	return int(buf[2]), nil // bNbrPorts
}

// setDevNodes fills in the device nodes of every interface that has a driver.
func setDevNodes(nodes []*ugenNode) {
	var drivers []string
	for _, n := range nodes {
		if n.info.Class == classHub {
			continue // its driver's children are the devices behind it
		}
		for _, in := range n.interfaces {
			if in.driver != "" {
				drivers = append(drivers, in.driver)
			}
		}
	}
	devNodes := ugen.DevNodes(drivers)
	for _, n := range nodes {
		for i := range n.interfaces {
			n.interfaces[i].devNodes = devNodes[n.interfaces[i].driver]
		}
	}
}
