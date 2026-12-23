//go:build freebsd

package ugen

import (
	"io/fs"
	"maps"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

// fakeTree replaces the directory and sysctl sources.
func fakeTree(t *testing.T, dirs map[string][]string, vars map[string]string) {
	t.Helper()
	origSysctl, origReadDir := sysctl, readDir
	t.Cleanup(func() { sysctl, readDir = origSysctl, origReadDir })
	sysctl = func(name string) (string, error) {
		if v, ok := vars[name]; ok {
			return v, nil
		}
		return "", unix.ENOENT
	}
	readDir = func(dir string) ([]string, error) {
		if names, ok := dirs[dir]; ok {
			return names, nil
		}
		return nil, fs.ErrNotExist
	}
}

func TestNodes(t *testing.T) {
	fakeTree(t, map[string][]string{"/dev": {"ugen1.1", "null", "ugen0.10", "ugen0.2", "usbctl", "ugen0.2x"}}, nil)
	got, err := Nodes()
	if want := []string{"/dev/ugen0.2", "/dev/ugen0.10", "/dev/ugen1.1"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("Nodes = %v, %v, want %v", got, err, want)
	}
	fakeTree(t, nil, nil)
	if _, err := Nodes(); err == nil {
		t.Error("no error without /dev")
	}
}

func TestControllerDriver(t *testing.T) {
	fakeTree(t, nil, map[string]string{"dev.usbus.1.%parent": "xhci0"})
	if got := ControllerDriver(1); got != "xhci0" {
		t.Errorf("ControllerDriver(1) = %q", got)
	}
	if got := ControllerDriver(2); got != "" {
		t.Errorf("ControllerDriver(2) = %q", got)
	}
}

func TestDevNodes(t *testing.T) {
	fakeTree(t, map[string][]string{
		"/dev":       {"dsp0", "mixer0", "dsp1", "hkbd0", "hidraw0", "ttyU0", "cuaU0", "cuaU1", "cuaU0.init", "null", "ugen0.2", "loop0"},
		"/dev/input": {"event0", "event3", "event4"},
	}, map[string]string{
		"dev.hidbus.0.%parent":      "usbhid0",
		"dev.hkbd.0.%parent":        "hidbus0",
		"dev.hidraw.0.%parent":      "hidbus0",
		"dev.usbhid.0.%parent":      "uhub0",
		"dev.pcm.0.%parent":         "uaudio0",
		"dev.pcm.1.%parent":         "hdaa0",
		"dev.loop.0.%parent":        "loop0", // a cycle must not hang
		"dev.uftdi.0.ttyname":       "U0",
		"kern.evdev.input.0.phys":   "sysmouse",
		"kern.evdev.input.3.phys":   "hkbd0",
		"dev.uhub.0.%parent":        "usbus0",
		"dev.unrelated.0.%parent":   "nexus0",
		"kern.evdev.input.4.unused": "x",
	})
	got := DevNodes([]string{"usbhid0", "uaudio0", "uftdi0", "umass0"})
	want := map[string][]string{
		"usbhid0": {"hidraw0", "hkbd0", "input/event3"},
		"uaudio0": {"dsp0", "mixer0"},
		"uftdi0":  {"cuaU0", "ttyU0"},
	}
	if !maps.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Errorf("DevNodes = %v\nwant %v", got, want)
	}
	if got := DevNodes(nil); len(got) != 0 {
		t.Errorf("DevNodes(nil) = %v", got)
	}
}
