//go:build freebsd

package ugen

import (
	"errors"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
	"samuelks.com/usb/internal/usberr"
)

// fakeIoctl makes every ioctl but the connected probe return the next of errs,
// and then nil. It returns the number of calls so far.
func fakeIoctl(t *testing.T, attached bool, errs ...error) *int {
	t.Helper()
	orig := sysIoctl
	t.Cleanup(func() { sysIoctl = orig })
	var calls int
	sysIoctl = func(_ int, req uintptr, _ unsafe.Pointer) error {
		if req == reqFSStop {
			if attached {
				return unix.EINVAL
			}
			return unix.ENOTTY
		}
		calls++
		if calls > len(errs) {
			return nil
		}
		return errs[calls-1]
	}
	return &calls
}

func TestIoctlErrors(t *testing.T) {
	always := make([]error, 2*ioctlAttempts)
	for i := range always {
		always[i] = unix.ENXIO
	}
	tests := []struct {
		name     string
		attached bool
		errs     []error
		want     error
		calls    int
	}{
		{"success", true, nil, nil, 1},
		{"spurious ENXIO", true, []error{unix.ENXIO, unix.EINTR}, nil, 3},
		{"unplugged", false, []error{unix.ENXIO}, usberr.ErrNoDevice, 1},
		{"unplugged with another errno", false, []error{unix.ENOTTY}, usberr.ErrNoDevice, 1},
		{"other errno", true, []error{unix.EIO}, unix.EIO, 1},
		{"mapped errno", true, []error{unix.EPERM}, usberr.ErrAccess, 1},
		{"gives up", true, always, unix.ENXIO, ioctlAttempts},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := fakeIoctl(t, tt.attached, tt.errs...)
			d := &Device{fd: -1}
			if err := d.DetachInterfaceDriver(0); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
			if *calls != tt.calls {
				t.Errorf("calls = %d, want %d", *calls, tt.calls)
			}
		})
	}
}

func TestErrno(t *testing.T) {
	for errno, want := range map[unix.Errno]error{
		unix.ENXIO:     usberr.ErrNoDevice,
		unix.ENODEV:    usberr.ErrNoDevice,
		unix.ETIMEDOUT: usberr.ErrTimeout,
		unix.EBUSY:     usberr.ErrBusy,
		unix.EACCES:    usberr.ErrAccess,
		unix.EPERM:     usberr.ErrAccess,
	} {
		if err := Errno(errno); !errors.Is(err, want) || !errors.Is(err, errno) {
			t.Errorf("Errno(%v) = %v, want both it and %v", errno, err, want)
		}
	}
	if err := Errno(unix.EIO); err != unix.EIO {
		t.Errorf("Errno(EIO) = %v, want it unchanged", err)
	}
	if err := Errno(nil); err != nil {
		t.Errorf("Errno(nil) = %v", err)
	}
}

func TestOpenErrors(t *testing.T) {
	orig := sysOpen
	defer func() { sysOpen = orig }()
	var modes []int
	fail := func(errs map[int]error) {
		modes = nil
		sysOpen = func(_ string, flags int) (int, error) {
			modes = append(modes, flags)
			if err := errs[flags]; err != nil {
				return -1, err
			}
			return 1000, nil
		}
	}
	fail(map[int]error{unix.O_RDWR: unix.EACCES})
	if _, err := Open("/dev/ugen0.1", true); err != nil || len(modes) != 2 {
		t.Errorf("read-only fallback: err = %v, opens = %v", err, modes)
	}
	if _, err := Open("/dev/ugen0.1", false); !errors.Is(err, usberr.ErrAccess) {
		t.Errorf("no permission = %v, want ErrAccess", err)
	}
	fail(map[int]error{unix.O_RDWR: unix.ENOENT})
	if _, err := Open("/dev/ugen0.1", true); !errors.Is(err, usberr.ErrNoDevice) || len(modes) != 1 {
		t.Errorf("missing node = %v after %d opens, want ErrNoDevice after 1", err, len(modes))
	}
}

func TestDeviceQueries(t *testing.T) {
	orig := sysIoctl
	defer func() { sysIoctl = orig }()
	var set altInterface
	sysIoctl = func(_ int, req uintptr, arg unsafe.Pointer) error {
		switch req {
		case reqGetAltInterface:
			(*altInterface)(arg).AltIndex = 3
		case reqSetAltInterface:
			set = *(*altInterface)(arg)
		case reqGetDeviceInfo:
			(*DeviceInfo)(arg).ConfigIndex = unconfigIndex
		case reqSetConfig:
			if v := *(*int32)(arg); v != 1 && v != unconfigIndex {
				t.Errorf("USB_SET_CONFIG %d", v)
			}
		case reqDoRequest:
			r := (*ctlRequest)(arg)
			if r.Request != SetupPacket(0xa0, 6, 0x2900, 0, 8) || r.Data == 0 || r.Flags != usbShortXferOK {
				t.Errorf("request = %+v", r)
			}
			r.ActLen = 7
		}
		return nil
	}
	d := &Device{fd: -1}
	if alt, err := d.AltSetting(1); alt != 3 || err != nil {
		t.Errorf("AltSetting = (%d, %v)", alt, err)
	}
	if err := d.SetAltSetting(1, 2); err != nil || set != (altInterface{1, 2}) {
		t.Errorf("SetAltSetting: %v, %+v", err, set)
	}
	if n, err := d.Request(0xa0, 6, 0x2900, 0, make([]byte, 8)); n != 7 || err != nil {
		t.Errorf("Request = (%d, %v)", n, err)
	}
	if err := d.SetConfig(-1); err != nil {
		t.Errorf("SetConfig(-1): %v", err)
	}
	if err := d.SetConfig(1); err == nil {
		t.Error("SetConfig succeeded though the device ended up unconfigured")
	}
}
