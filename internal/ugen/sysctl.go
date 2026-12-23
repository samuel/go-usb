//go:build freebsd

package ugen

import (
	"os"
	"regexp"
	"slices"
	"strconv"

	"golang.org/x/sys/unix"
)

// The device tree is read from the dev.<driver>.<unit> sysctls. Tests replace
// these.
var (
	sysctl  = unix.Sysctl
	readDir = func(dir string) ([]string, error) {
		f, err := os.Open(dir)
		if err != nil {
			return nil, err
		}
		names, err := f.Readdirnames(-1)
		_ = f.Close() // only read from
		return names, err
	}
)

var nodeRE = regexp.MustCompile(`^ugen(\d+)\.(\d+)$`)

// Nodes returns the paths of the ugen device nodes, by bus and then device.
func Nodes() ([]string, error) {
	names, err := readDir("/dev")
	if err != nil {
		return nil, err
	}
	type node struct {
		bus, dev int
		path     string
	}
	var nodes []node
	for _, name := range names {
		m := nodeRE.FindStringSubmatch(name)
		if m == nil {
			continue
		}
		bus, _ := strconv.Atoi(m[1])
		dev, _ := strconv.Atoi(m[2])
		nodes = append(nodes, node{bus, dev, "/dev/" + name})
	}
	slices.SortFunc(nodes, func(a, b node) int {
		if a.bus != b.bus {
			return a.bus - b.bus
		}
		return a.dev - b.dev
	})
	paths := make([]string, len(nodes))
	for i, n := range nodes {
		paths[i] = n.path
	}
	return paths, nil
}

// ControllerDriver returns the name and unit of a bus's host controller driver,
// such as "xhci0", or "" if unknown.
func ControllerDriver(bus int) string {
	name, _ := parent("usbus" + strconv.Itoa(bus))
	return name
}

var unitRE = regexp.MustCompile(`^([a-zA-Z_][a-zA-Z0-9_]*?)(\d+)$`)

// variable returns a device's dev.<driver>.<unit>.<name> sysctl.
func variable(device, name string) (string, bool) {
	m := unitRE.FindStringSubmatch(device)
	if m == nil {
		return "", false
	}
	v, err := sysctl("dev." + m[1] + "." + m[2] + "." + name)
	return v, err == nil && v != ""
}

func parent(device string) (string, bool) { return variable(device, "%parent") }

// maxTreeDepth bounds a walk up the device tree.
const maxTreeDepth = 16

// ownerOf returns the first of drivers that is device or an ancestor of it.
func ownerOf(device string, drivers []string) (string, bool) {
	for range maxTreeDepth {
		if slices.Contains(drivers, device) {
			return device, true
		}
		var ok bool
		if device, ok = parent(device); !ok {
			return "", false
		}
	}
	return "", false
}

// nodeDevices maps the device nodes that are not named after their driver to
// the driver.
var nodeDevices = map[string]string{"dsp": "pcm", "mixer": "pcm"}

// DevNodes returns the device nodes, relative to /dev, that belong to each of
// the given interface drivers or to devices attached below it, such as
// "hidraw0", "cuaU0", "dsp0", and "input/event3".
//
// It does not find disks: nothing in sysctl links CAM's da(4) devices to their
// umass(4) device.
func DevNodes(drivers []string) map[string][]string {
	nodes := map[string][]string{}
	if len(drivers) == 0 {
		return nodes
	}
	names, _ := readDir("/dev") // best effort
	slices.Sort(names)
	for _, name := range names {
		m := unitRE.FindStringSubmatch(name)
		if m == nil {
			continue
		}
		device := name
		if drv, ok := nodeDevices[m[1]]; ok {
			device = drv + m[2]
		}
		if owner, ok := ownerOf(device, drivers); ok {
			nodes[owner] = append(nodes[owner], name)
		}
	}
	events, _ := readDir("/dev/input") // best effort
	slices.Sort(events)
	for _, name := range events {
		m := unitRE.FindStringSubmatch(name)
		if m == nil || m[1] != "event" {
			continue
		}
		phys, err := sysctl("kern.evdev.input." + m[2] + ".phys")
		if err != nil {
			continue
		}
		if owner, ok := ownerOf(phys, drivers); ok {
			nodes[owner] = append(nodes[owner], "input/"+name)
		}
	}
	// Serial drivers publish the suffix of their cua and tty nodes.
	for _, drv := range drivers {
		tty, ok := variable(drv, "ttyname")
		if !ok {
			continue
		}
		for _, name := range []string{"cua" + tty, "tty" + tty} {
			if slices.Contains(names, name) {
				nodes[drv] = append(nodes[drv], name)
			}
		}
	}
	return nodes
}

// StreamsEnabled reports whether the xHCI driver supports bulk streams. They are
// off by default. The driver consults hw.usb.xhci.streams when it configures an
// endpoint.
func StreamsEnabled() bool {
	v, err := unix.SysctlUint32("hw.usb.xhci.streams")
	return err == nil && v != 0
}
