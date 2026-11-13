//go:build linux

package usbfs

import (
	"context"
	"errors"
	"math"
	"slices"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// These tests exercise the request-building logic of every DeviceDesc method
// without hardware, by swapping the package's sysIoctl for a fake that records the
// request number and decodes or fills the argument struct.

// fakeIoctl installs fn as the package's raw ioctl for the duration of the test.
func fakeIoctl(t *testing.T, fn func(fd int, request IoctlRequest, data unsafe.Pointer) (int, error)) {
	t.Helper()
	orig := sysIoctl
	t.Cleanup(func() { sysIoctl = orig })
	sysIoctl = fn
}

func TestEffectiveTimeoutMs(t *testing.T) {
	if got := effectiveTimeoutMs(context.Background()); got != 0 {
		t.Errorf("no deadline = %d, want 0 (block indefinitely)", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if got := effectiveTimeoutMs(ctx); got == 0 || got > 5000 {
		t.Errorf("5s deadline = %d, want within (0,5000]", got)
	}
	// A deadline beyond MaxUint32 ms (about 49.7 days) clamps instead of
	// wrapping, which could otherwise produce 0, "wait indefinitely".
	for _, d := range []time.Duration{50 * 24 * time.Hour, (1<<32 + 1) * time.Millisecond, 100 * 365 * 24 * time.Hour} {
		far, cancel := context.WithTimeout(context.Background(), d)
		if got := effectiveTimeoutMs(far); got != math.MaxUint32 {
			t.Errorf("%v deadline = %d, want MaxUint32", d, got)
		}
		cancel()
	}
	past, cancel2 := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel2()
	if got := effectiveTimeoutMs(past); got != 1 {
		t.Errorf("expired deadline = %d, want 1 (clamped)", got)
	}
}

func TestControlTransferBuildsRequest(t *testing.T) {
	var gotReq IoctlRequest
	var got usbfsCtrlTransfer
	fakeIoctl(t, func(_ int, req IoctlRequest, data unsafe.Pointer) (int, error) {
		gotReq, got = req, *(*usbfsCtrlTransfer)(data)
		return int(got.Length), nil
	})
	d := &DeviceDesc{fd: 7}
	n, err := d.ControlTransfer(context.Background(), 0x80, 0x06, 0x0102, 0x0409, []byte{1, 2, 3, 4})
	if err != nil {
		t.Fatal(err)
	}
	if gotReq != USBDEVFS_CONTROL {
		t.Errorf("request = %#x, want USBDEVFS_CONTROL %#x", uint32(gotReq), uint32(USBDEVFS_CONTROL))
	}
	if got.RequestType != 0x80 || got.Request != 0x06 || got.Value != 0x0102 || got.Index != 0x0409 || got.Length != 4 || got.Data == 0 {
		t.Errorf("ctrltransfer = %+v, want type 0x80 req 0x06 val 0x0102 idx 0x0409 len 4 data!=0", got)
	}
	if n != 4 {
		t.Errorf("n = %d, want 4", n)
	}
}

func TestBulkTransferBuildsRequest(t *testing.T) {
	var gotReq IoctlRequest
	var got usbfsBulkTransfer
	fakeIoctl(t, func(_ int, req IoctlRequest, data unsafe.Pointer) (int, error) {
		gotReq, got = req, *(*usbfsBulkTransfer)(data)
		return int(got.Length), nil
	})
	d := &DeviceDesc{fd: 7}
	if _, err := d.BulkTransfer(context.Background(), 0x01, DirectionIn, make([]byte, 8)); err != nil {
		t.Fatal(err)
	}
	if gotReq != USBDEVFS_BULK {
		t.Errorf("request = %#x, want USBDEVFS_BULK", uint32(gotReq))
	}
	if got.Endpoint != 0x81 || got.Length != 8 || got.Data == 0 {
		t.Errorf("bulktransfer = %+v, want endpoint 0x81 (ep|IN) len 8 data!=0", got)
	}
}

func TestInterfaceAndConfigRequests(t *testing.T) {
	tests := []struct {
		name    string
		call    func(d *DeviceDesc) error
		wantReq IoctlRequest
		wantVal uint32
	}{
		{"ClaimInterface", func(d *DeviceDesc) error { return d.ClaimInterface(context.Background(), 3) }, USBDEVFS_CLAIMINTERFACE, 3},
		{"ReleaseInterface", func(d *DeviceDesc) error { return d.ReleaseInterface(context.Background(), 3) }, USBDEVFS_RELEASEINTERFACE, 3},
		{"SetConfiguration", func(d *DeviceDesc) error { return d.SetConfiguration(context.Background(), 2) }, USBDEVFS_SETCONFIGURATION, 2},
		{"ClearHalt", func(d *DeviceDesc) error { return d.ClearHalt(context.Background(), 0x81) }, USBDEVFS_CLEAR_HALT, 0x81},
		{"ResetEndpoint", func(d *DeviceDesc) error { return d.ResetEndpoint(context.Background(), 0x02) }, USBDEVFS_RESETEP, 0x02},
		{"ClaimPort", func(d *DeviceDesc) error { return d.ClaimPort(context.Background(), 4) }, USBDEVFS_CLAIM_PORT, 4},
		{"ReleasePort", func(d *DeviceDesc) error { return d.ReleasePort(context.Background(), 4) }, USBDEVFS_RELEASE_PORT, 4},
		{"DropPrivileges", func(d *DeviceDesc) error { return d.DropPrivileges(context.Background(), 0x3) }, USBDEVFS_DROP_PRIVILEGES, 0x3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotReq IoctlRequest
			var gotVal uint32
			fakeIoctl(t, func(_ int, req IoctlRequest, data unsafe.Pointer) (int, error) {
				// These all pass a pointer to a single 32-bit value.
				gotReq, gotVal = req, *(*uint32)(data)
				return 0, nil
			})
			if err := tt.call(&DeviceDesc{fd: 7}); err != nil {
				t.Fatal(err)
			}
			if gotReq != tt.wantReq {
				t.Errorf("request = %#x, want %#x", uint32(gotReq), uint32(tt.wantReq))
			}
			if gotVal != tt.wantVal {
				t.Errorf("value = %d, want %d", gotVal, tt.wantVal)
			}
		})
	}
}

func TestSetInterfaceAltBuildsRequest(t *testing.T) {
	var gotReq IoctlRequest
	var got usbfsSetInterface
	fakeIoctl(t, func(_ int, req IoctlRequest, data unsafe.Pointer) (int, error) {
		gotReq, got = req, *(*usbfsSetInterface)(data)
		return 0, nil
	})
	if err := (&DeviceDesc{fd: 7}).SetInterfaceAlt(1, 2); err != nil {
		t.Fatal(err)
	}
	if gotReq != USBDEVFS_SETINTERFACE || got.Iface != 1 || got.AltSetting != 2 {
		t.Errorf("setinterface req=%#x %+v, want SETINTERFACE iface 1 alt 2", uint32(gotReq), got)
	}
}

func TestCapabilitiesReadsBack(t *testing.T) {
	fakeIoctl(t, func(_ int, req IoctlRequest, data unsafe.Pointer) (int, error) {
		if req != USBDEVFS_GET_CAPABILITIES {
			t.Errorf("request = %#x, want GET_CAPABILITIES", uint32(req))
		}
		*(*uint32)(data) = 0x1f
		return 0, nil
	})
	caps, err := (&DeviceDesc{fd: 7}).Capabilities(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if caps != 0x1f {
		t.Errorf("caps = %#x, want 0x1f", caps)
	}
}

func TestSpeedMapsReturnValue(t *testing.T) {
	fakeIoctl(t, func(_ int, req IoctlRequest, data unsafe.Pointer) (int, error) {
		if req != USBDEVFS_GET_SPEED || data != nil {
			t.Errorf("GET_SPEED takes no argument; req=%#x data=%v", uint32(req), data)
		}
		return int(USBFSSpeedSuper), nil
	})
	s, err := (&DeviceDesc{fd: 7}).Speed(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s != USBFSSpeedSuper {
		t.Errorf("speed = %d, want USBFSSpeedSuper", s)
	}
}

func TestDriverTrimsNULAndHandlesENODATA(t *testing.T) {
	fakeIoctl(t, func(_ int, req IoctlRequest, data unsafe.Pointer) (int, error) {
		if req != USBDEVFS_GETDRIVER {
			t.Errorf("request = %#x, want GETDRIVER", uint32(req))
		}
		drv := (*getDriverS)(data)
		copy(drv.Driver[:], "usbhid") // the rest stays NUL
		return 0, nil
	})
	name, err := (&DeviceDesc{fd: 7}).Driver(0)
	if err != nil {
		t.Fatal(err)
	}
	if name != "usbhid" {
		t.Errorf("driver = %q, want usbhid (NUL-trimmed)", name)
	}

	// ENODATA means no driver is bound, which reports as "" and no error.
	fakeIoctl(t, func(_ int, _ IoctlRequest, _ unsafe.Pointer) (int, error) {
		return 0, unix.ENODATA
	})
	name, err = (&DeviceDesc{fd: 7}).Driver(0)
	if err != nil || name != "" {
		t.Errorf("Driver with ENODATA = (%q, %v), want (\"\", nil)", name, err)
	}
}

func TestConnectInfoReadsBack(t *testing.T) {
	fakeIoctl(t, func(_ int, req IoctlRequest, data unsafe.Pointer) (int, error) {
		if req != USBDEVFS_CONNECTINFO {
			t.Errorf("request = %#x, want CONNECTINFO", uint32(req))
		}
		ci := (*usbfsConnectInfo)(data)
		ci.DevNum = 7
		ci.Slow = 1
		return 0, nil
	})
	devNum, lowSpeed, err := (&DeviceDesc{fd: 7}).ConnectInfo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if devNum != 7 || !lowSpeed {
		t.Errorf("ConnectInfo = (%d, %t), want (7, true)", devNum, lowSpeed)
	}
}

func TestHubPortInfoReadsBack(t *testing.T) {
	fakeIoctl(t, func(_ int, req IoctlRequest, data unsafe.Pointer) (int, error) {
		if req != USBDEVFS_HUB_PORTINFO {
			t.Errorf("request = %#x, want HUB_PORTINFO", uint32(req))
		}
		info := (*usbfsHubPortInfo)(data)
		info.NumPorts = 3
		info.Port[0], info.Port[1], info.Port[2] = 0, 4, 0
		return 0, nil
	})
	n, ports, err := (&DeviceDesc{fd: 7}).HubPortInfo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 || len(ports) != 3 || ports[1] != 4 {
		t.Errorf("HubPortInfo = (%d, %v), want (3, [0 4 0])", n, ports)
	}
}

func TestResetDeviceTakesNoArgument(t *testing.T) {
	var gotReq IoctlRequest
	var gotData unsafe.Pointer
	fakeIoctl(t, func(_ int, req IoctlRequest, data unsafe.Pointer) (int, error) {
		gotReq, gotData = req, data
		return 0, nil
	})
	if err := (&DeviceDesc{fd: 7}).ResetDevice(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gotReq != USBDEVFS_RESET || gotData != nil {
		t.Errorf("ResetDevice req=%#x data=%v, want RESET with nil data", uint32(gotReq), gotData)
	}
}

func TestDetachKernelDriverUsesProxyIoctl(t *testing.T) {
	var gotReq IoctlRequest
	var got usbfsIoctl
	fakeIoctl(t, func(_ int, req IoctlRequest, data unsafe.Pointer) (int, error) {
		gotReq, got = req, *(*usbfsIoctl)(data)
		return 0, nil
	})
	if err := (&DeviceDesc{fd: 7}).DetachKernelDriver(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	if gotReq != USBDEVFS_IOCTL {
		t.Errorf("request = %#x, want USBDEVFS_IOCTL (proxy)", uint32(gotReq))
	}
	if got.Iface != 2 || got.Code != uint32(USBDEVFS_DISCONNECT) {
		t.Errorf("proxy ioctl = %+v, want iface 2 code DISCONNECT", got)
	}
}

// TestStartAsyncDurableError checks that a failed start keeps reporting its error.
// An fd of -1 makes the first StartAsync fail with EBADF after its sync.Once has
// fired; a later call returning a false nil would let the caller submit a URB with
// no poller to reap it, hanging the transfer forever.
//
// StartAsync calls epoll and eventfd directly rather than through the package's
// ioctl, so this drives real syscalls.
func TestStartAsyncDurableError(t *testing.T) {
	d := &DeviceDesc{fd: -1, epfd: -1, evfd: -1, inflight: map[*URB]struct{}{}}
	if err := d.StartAsync(func(*URB) {}); err == nil {
		t.Fatal("first StartAsync: want error from invalid fd, got nil")
	}
	if err := d.StartAsync(func(*URB) {}); err == nil {
		t.Fatal("second StartAsync returned nil after a failed start (false success)")
	}
}

// TestControlTransferRejectsLongData checks that a data stage longer than the
// 16-bit wLength can express is rejected rather than silently truncated.
func TestControlTransferRejectsLongData(t *testing.T) {
	var called bool
	fakeIoctl(t, func(int, IoctlRequest, unsafe.Pointer) (int, error) {
		called = true
		return 0, nil
	})
	d := &DeviceDesc{fd: 7}
	if _, err := d.ControlTransfer(context.Background(), 0x80, 0x06, 0, 0, make([]byte, 0x10000)); err == nil {
		t.Error("a 65536-byte control transfer was accepted")
	}
	if called {
		t.Error("the oversized request reached the kernel")
	}
	if _, err := d.ControlTransfer(context.Background(), 0x80, 0x06, 0, 0, make([]byte, 0xFFFF)); err != nil {
		t.Errorf("a 65535-byte control transfer was rejected: %v", err)
	}
}

// On a kernel without USBDEVFS_DISCONNECT_CLAIM (ENOTTY), detach-and-claim
// falls back to querying the driver, detaching it unless it is usbfs, and
// claiming.
func TestDetachAndClaimFallback(t *testing.T) {
	cases := []struct {
		name    string
		driver  string // "" means GETDRIVER reports ENODATA
		wantOps []IoctlRequest
		wantErr error
	}{
		{"driver bound", "usbhid", []IoctlRequest{USBDEVFS_DISCONNECT_CLAIM, USBDEVFS_GETDRIVER, USBDEVFS_IOCTL, USBDEVFS_CLAIMINTERFACE}, nil},
		{"no driver", "", []IoctlRequest{USBDEVFS_DISCONNECT_CLAIM, USBDEVFS_GETDRIVER, USBDEVFS_CLAIMINTERFACE}, nil},
		{"usbfs owns it", "usbfs", []IoctlRequest{USBDEVFS_DISCONNECT_CLAIM, USBDEVFS_GETDRIVER}, unix.EBUSY},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var ops []IoctlRequest
			var claimed int32 = -1
			fakeIoctl(t, func(_ int, req IoctlRequest, data unsafe.Pointer) (int, error) {
				ops = append(ops, req)
				switch req {
				case USBDEVFS_DISCONNECT_CLAIM:
					return 0, unix.ENOTTY
				case USBDEVFS_GETDRIVER:
					if tc.driver == "" {
						return 0, unix.ENODATA
					}
					copy((*getDriverS)(data).Driver[:], tc.driver)
				case USBDEVFS_CLAIMINTERFACE:
					claimed = *(*int32)(data)
				}
				return 0, nil
			})
			err := (&DeviceDesc{fd: 7}).DetachKernelDriverAndClaimInterface(context.Background(), 3)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Errorf("err = %v, want %v", err, tc.wantErr)
				}
			} else if err != nil || claimed != 3 {
				t.Errorf("err = %v, claimed %d, want interface 3 claimed", err, claimed)
			}
			if !slices.Equal(ops, tc.wantOps) {
				t.Errorf("ioctls = %#x, want %#x", ops, tc.wantOps)
			}
		})
	}
}
