//go:build freebsd

package ugen

import (
	"maps"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const attachEvent = "!system=USB subsystem=DEVICE type=ATTACH ugen=ugen0.2 cdev=ugen0.2 vendor=0x0627 product=0x0001 devclass=0x00 " +
	`devsubclass=0x00 sernum="68284-0000:00:02.0-1" release=0x0000 mode=host port=5 parent=ugen0.1` + "\n"

func TestParseEvent(t *testing.T) {
	tests := []struct {
		name, in string
		want     map[string]string // nil if not a USB notification
	}{
		{"attach", attachEvent, map[string]string{
			"system": "USB", "subsystem": "DEVICE", "type": "ATTACH", "ugen": "ugen0.2", "cdev": "ugen0.2",
			"vendor": "0x0627", "product": "0x0001", "devclass": "0x00", "devsubclass": "0x00",
			"sernum": "68284-0000:00:02.0-1", "release": "0x0000", "mode": "host", "port": "5", "parent": "ugen0.1",
		}},
		{"escaped quotes", `!system=USB sernum="a \"b\" \\ c=d" port=1`, map[string]string{"system": "USB", "sernum": `a "b" \ c=d`, "port": "1"}},
		{"empty values", `!system=USB sernum="" ugen= port=1`, map[string]string{"system": "USB", "sernum": "", "ugen": "", "port": "1"}},
		{"NUL terminated", "!system=USB type=DETACH\n\x00", map[string]string{"system": "USB", "type": "DETACH"}},
		{"unterminated quote", `!system=USB sernum="abc`, map[string]string{"system": "USB", "sernum": "abc"}},
		{"trailing backslash", `!system=USB sernum="abc\`, map[string]string{"system": "USB", "sernum": `abc\`}},
		{"other system", "!system=DEVFS subsystem=CDEV type=CREATE cdev=ugen0.2\n", nil},
		{"driver attach", "+umass0 at bus=0 hubaddr=1 on uhub0\n", nil},
		{"nomatch", "? at bus=0 on uhub0\n", nil},
		{"empty", "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseEvent(tt.in)
			if ok != (tt.want != nil) {
				t.Fatalf("ok = %v", ok)
			}
			if ok && !maps.Equal(got, tt.want) {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

// setEventPaths points the reader at sources in a temporary directory.
func setEventPaths(t *testing.T) {
	t.Helper()
	devd, devctl, retry := devdPath, devctlPath, hotplugRetry
	t.Cleanup(func() { devdPath, devctlPath, hotplugRetry = devd, devctl, retry })
	dir := t.TempDir()
	devdPath, devctlPath = filepath.Join(dir, "devd"), filepath.Join(dir, "devctl")
	hotplugRetry = 5 * time.Millisecond
}

func listenDevd(t *testing.T) int {
	t.Helper()
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	_ = unix.Unlink(devdPath) // absent the first time
	if err := unix.Bind(fd, &unix.SockaddrUnix{Name: devdPath}); err != nil {
		t.Fatal(err)
	}
	if err := unix.Listen(fd, 1); err != nil {
		t.Fatal(err)
	}
	return fd
}

func accept(t *testing.T, l int) int {
	t.Helper()
	fd, _, err := unix.Accept(l)
	if err != nil {
		t.Fatal(err)
	}
	return fd
}

func write(t *testing.T, fd int, s string) {
	t.Helper()
	if _, err := unix.Write(fd, []byte(s)); err != nil {
		t.Fatal(err)
	}
}

// send sends one record as devd does. Without MSG_EOR records run together.
func send(t *testing.T, fd int, s string) {
	t.Helper()
	if err := unix.Sendto(fd, []byte(s), unix.MSG_EOR, nil); err != nil {
		t.Fatal(err)
	}
}

func startReader(t *testing.T) (r *HotplugReader, next func() string) {
	t.Helper()
	events := make(chan string, 10)
	r, err := NewHotplugReader(
		func(vars map[string]string) { events <- vars["ugen"] },
		func() { events <- "lost" },
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Stop() })
	return r, func() string {
		t.Helper()
		select {
		case ev := <-events:
			return ev
		case <-time.After(5 * time.Second):
			t.Fatal("no event")
			return ""
		}
	}
}

func TestHotplugDevd(t *testing.T) {
	setEventPaths(t)
	l := listenDevd(t)
	r, next := startReader(t)
	c := accept(t, l)
	send(t, c, "!system=IFNET subsystem=em0 type=LINK_UP\n")
	send(t, c, attachEvent)
	if ev := next(); ev != "ugen0.2" {
		t.Errorf("event = %q", ev)
	}

	// devd restarts.
	_ = unix.Close(c)
	_ = unix.Close(l)
	if ev := next(); ev != "lost" {
		t.Errorf("after devd exits: %q", ev)
	}
	l = listenDevd(t)
	c = accept(t, l)
	if ev := next(); ev != "lost" {
		t.Errorf("after devd returns: %q", ev)
	}
	send(t, c, attachEvent)
	if ev := next(); ev != "ugen0.2" {
		t.Errorf("event after a reconnect = %q", ev)
	}
	for range 2 {
		if err := r.Stop(); err != nil {
			t.Errorf("Stop: %v", err)
		}
	}
	_ = unix.Close(c)
	_ = unix.Close(l)
}

// TestHotplugDevctl checks the fallback, which discards the events queued
// before it starts.
func TestHotplugDevctl(t *testing.T) {
	setEventPaths(t)
	if err := unix.Mkfifo(devctlPath, 0o600); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(devctlPath, unix.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd) //nolint:errcheck // test cleanup
	write(t, fd, "!system=USB type=ATTACH ugen=ugen0.9\n")
	_, next := startReader(t)
	write(t, fd, attachEvent)
	if ev := next(); ev != "ugen0.2" {
		t.Errorf("event = %q, want only the one sent after the start", ev)
	}
}

func TestHotplugNoSource(t *testing.T) {
	setEventPaths(t)
	if _, err := NewHotplugReader(nil, nil); err == nil {
		t.Error("no error without an event source")
	}
}
