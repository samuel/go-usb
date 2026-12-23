//go:build usbhw

package qemutest

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
	"samuelks.com/usb"
)

func logKernelConfig(*testing.T) {}

// setSysctl sets an integer sysctl.
func setSysctl(t *testing.T, name string, v int32) {
	t.Helper()
	b, err := unix.BytePtrFromString(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, errno := unix.Syscall6(unix.SYS___SYSCTLBYNAME, uintptr(unsafe.Pointer(b)), uintptr(len(name)),
		0, 0, uintptr(unsafe.Pointer(&v)), unsafe.Sizeof(v)); errno != 0 {
		t.Fatalf("set sysctl %s: %v", name, errno)
	}
}

// requireStreamIO skips the test: QEMU's xHCI rejects the kernel's Set TR Dequeue
// Pointer command for a stream, which leaves the Stream Context Type unset, so no
// stream transfer runs.
func requireStreamIO(t *testing.T) {
	t.Helper()
	t.Skip("FreeBSD's bulk streams do not run on QEMU's xHCI")
}

// enableStreams turns on the kernel's support for bulk streams for the alternate
// settings selected afterwards.
func enableStreams(t *testing.T) {
	t.Helper()
	setSysctl(t, "hw.usb.xhci.streams", 1)
}

var settle sync.Once

// settleBus waits until the bus stops changing. The guest starts the tests while
// the kernel is still finding devices and attaching drivers to them.
func settleBus(t *testing.T) {
	t.Helper()
	settle.Do(func() {
		c := usb.NewContext()
		defer func() { _ = c.Close() }()
		var last string
		var since time.Time
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			devs, err := c.EnumerateDevices(context.Background())
			if err != nil {
				t.Logf("enumerate: %v", err)
				continue
			}
			var b strings.Builder
			for _, d := range flatten(devs) {
				fmt.Fprint(&b, d.DevPath)
				for _, in := range d.Interfaces {
					fmt.Fprint(&b, " ", in.Driver, in.DevNodes)
				}
			}
			if state := b.String(); state != last || state == "" {
				last, since = state, time.Now()
			} else if time.Since(since) > 2*time.Second {
				return
			}
		}
		t.Log("the bus did not settle")
	})
}

func openInterface(t *testing.T, dev *usb.Device, ifaceNum int) *usb.DeviceHandle {
	t.Helper()
	h, err := dev.Open(usb.WithAutoDetachKernelDriver())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	if err := h.ClaimInterface(context.Background(), ifaceNum); err != nil {
		t.Fatalf("ClaimInterface(%d): %v", ifaceNum, err)
	}
	return h
}

func requireKeyboard(t *testing.T) (*usb.Device, int, int) {
	t.Helper()
	dev := requireDevice(t, "HID device", func(d *usb.Device) bool {
		return openable(d) && hasInterfaceClass(d, classHID)
	})
	num, _, ep, ok := interfaceWithEndpoint(dev, classHID, xferInterrupt, usb.DirectionIn)
	if !ok {
		t.Fatal("HID device has no interrupt-IN endpoint")
	}
	return dev, num, int(ep.EndpointAddress)
}

// TestInterfaceState checks what enumeration reports about a bound keyboard.
func TestInterfaceState(t *testing.T) {
	dev, _, _ := requireKeyboard(t)
	in := dev.Interfaces[0]
	t.Logf("driver=%q nodes=%q endpoints=%d power=%s", in.Driver, in.DevNodes, len(in.Endpoints), dev.MaxPower)
	if in.Driver == "" || len(in.Endpoints) != 1 {
		t.Errorf("interface = %+v, want a driver and one endpoint", in)
	}
	if !slices.ContainsFunc(in.DevNodes, func(n string) bool { return strings.HasPrefix(n, "input/event") }) {
		t.Errorf("DevNodes = %q, want an input/event node", in.DevNodes)
	}
}

// TestCloseReattaches checks that Close gives a detached interface its driver
// back, and that claiming a bound one without auto-detach is refused.
func TestCloseReattaches(t *testing.T) {
	dev, num, _ := requireKeyboard(t)
	ctx := context.Background()
	h, err := dev.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	if err := h.ClaimInterface(ctx, num); !errors.Is(err, usb.ErrBusy) {
		t.Fatalf("ClaimInterface of a bound interface = %v, want ErrBusy", err)
	}
	if err := h.DetachKernelDriver(ctx, num); err != nil {
		t.Fatalf("DetachKernelDriver: %v", err)
	}
	if drv, err := h.KernelDriver(ctx, num); err != nil || drv != "" {
		t.Fatalf("driver after detach = %q, %v", drv, err)
	}
	if err := h.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	h2, err := dev.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h2.Close() }()
	if drv, err := h2.KernelDriver(ctx, num); err != nil || drv == "" {
		t.Errorf("driver after Close = %q, %v; want one", drv, err)
	}
}

// TestReconfigure covers the operations that destroy descriptors with active
// transfers: an alternate setting change on the first interface, a reset, and a
// configuration change. Transfers in flight must end, on this handle and on
// another, and both handles must work afterwards.
func TestReconfigure(t *testing.T) {
	dev, num, ep := requireKeyboard(t)
	h := openInterface(t, dev, num)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	other, err := dev.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()

	product := func(what string) {
		t.Helper()
		for name, h := range map[string]*usb.DeviceHandle{"handle": h, "other handle": other} {
			if s, err := h.ProductString(ctx); err != nil || s != dev.Product {
				t.Errorf("%s: ProductString after %s = %q, %v", name, what, s, err)
			}
		}
	}
	pend := func() []*usb.Transfer {
		t.Helper()
		var trs []*usb.Transfer
		for range 3 {
			tr, err := h.SubmitInterrupt(ep, usb.DirectionIn, make([]byte, 8))
			if err != nil {
				t.Fatalf("SubmitInterrupt: %v", err)
			}
			trs = append(trs, tr)
		}
		return trs
	}
	ended := func(what string, trs []*usb.Transfer) {
		t.Helper()
		for _, tr := range trs {
			select {
			case <-tr.Done():
				if tr.Status() != usb.TransferCancelled {
					t.Errorf("status after %s = %s, want cancelled", what, tr.Status())
				}
			default:
				t.Errorf("transfer still pending after %s", what)
			}
		}
	}
	product("open")

	trs := pend()
	if err := h.SetInterfaceAltSetting(ctx, num, 0); err != nil {
		t.Fatalf("SetInterfaceAltSetting: %v", err)
	}
	ended("SetInterfaceAltSetting", trs)
	if drv, err := h.KernelDriver(ctx, num); err != nil || drv != "" {
		t.Errorf("driver after SetInterfaceAltSetting = %q, %v; want none", drv, err)
	}
	product("SetInterfaceAltSetting")

	trs = pend()
	if err := h.Reset(ctx); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	ended("Reset", trs)
	product("Reset")
	if _, err := h.SubmitInterrupt(ep, usb.DirectionIn, make([]byte, 8)); err == nil {
		t.Error("submit without a claim after Reset succeeded")
	}
	if drv, err := h.KernelDriver(ctx, num); err != nil || drv == "" {
		t.Errorf("driver after Reset = %q, %v; want one", drv, err)
	}

	want, err := h.ActiveConfiguration(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.SetConfiguration(ctx, 0); err != nil {
		t.Fatalf("SetConfiguration(0): %v", err)
	}
	if got, err := h.ActiveConfiguration(ctx); err != nil || got != 0 {
		t.Errorf("configuration = %d, %v; want 0", got, err)
	}
	if err := h.SetConfiguration(ctx, want); err != nil {
		t.Fatalf("SetConfiguration(%d): %v", want, err)
	}
	if got, err := h.ActiveConfiguration(ctx); err != nil || got != want {
		t.Errorf("configuration = %d, %v; want %d", got, err, want)
	}
	product("SetConfiguration")
	if err := h.ClaimInterface(ctx, num); err != nil {
		t.Fatalf("ClaimInterface after SetConfiguration: %v", err)
	}
	for _, tr := range pend() {
		if err := tr.Cancel(); err != nil {
			t.Error(err)
		}
		if _, err := tr.Wait(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("cancelled transfer = %v", err)
		}
	}
}

// TestSlotExhaustion fills the kernel's transfer table.
func TestSlotExhaustion(t *testing.T) {
	dev, num, ep := requireKeyboard(t)
	h := openInterface(t, dev, num)
	var trs []*usb.Transfer
	var err error
	for err == nil && len(trs) < 200 {
		var tr *usb.Transfer
		if tr, err = h.SubmitInterrupt(ep, usb.DirectionIn, make([]byte, 8)); err == nil {
			trs = append(trs, tr)
		}
	}
	t.Logf("%d transfers in flight, then: %v", len(trs), err)
	if len(trs) < 32 || err == nil {
		t.Errorf("in flight = %d, err = %v", len(trs), err)
	}
	if !errors.Is(err, usb.ErrBusy) {
		t.Errorf("err = %v, want ErrBusy", err)
	}
	start := time.Now()
	for _, tr := range trs {
		_ = tr.Cancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for i, tr := range trs {
		if _, err := tr.Wait(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("transfer %d = %v", i, err)
		}
	}
	t.Logf("cancelled in %v", time.Since(start))
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := h.ProductString(ctx); err != nil {
		t.Errorf("control transfer afterwards: %v", err)
	}
}

// TestControlErrors checks that a stalled request is reported and leaves
// endpoint zero usable.
func TestControlErrors(t *testing.T) {
	dev, _, _ := requireKeyboard(t)
	h, err := dev.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := h.ControlTransfer(ctx, 0xc0, 0x55, 0, 0, make([]byte, 64)); !errors.Is(err, usb.ErrTransferStall) {
		t.Errorf("unknown vendor request = %v, want ErrTransferStall", err)
	}
	if s, err := h.ProductString(ctx); err != nil || s != dev.Product {
		t.Errorf("ProductString after a stall = %q, %v", s, err)
	}
}

// TestRootHub reads the root hub's ports, one of which holds the keyboard.
func TestRootHub(t *testing.T) {
	dev, _, _ := requireKeyboard(t)
	hub := requireDevice(t, "root hub", func(d *usb.Device) bool {
		return d.HostControllerDriver != "" && d.BusNum == dev.BusNum
	})
	h, err := hub.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	info, err := h.HubPortInfo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("controller=%s ports=%v", hub.HostControllerDriver, info.Ports)
	if info.NumPorts != hub.NumPorts || info.NumPorts == 0 {
		t.Errorf("NumPorts = %d, enumerated %d", info.NumPorts, hub.NumPorts)
	}
	if int(info.Ports[dev.Port-1]) != dev.DevNum {
		t.Errorf("port %d holds device %d, want %d", dev.Port, info.Ports[dev.Port-1], dev.DevNum)
	}
}

// TestLargeRead reads from the disk with transfers of up to the largest size.
func TestLargeRead(t *testing.T) {
	dev := requireDevice(t, "mass-storage device", func(d *usb.Device) bool {
		return openable(d) && hasInterfaceClass(d, classMassStorage)
	})
	num, _, epOut, _ := interfaceWithEndpoint(dev, classMassStorage, xferBulk, usb.DirectionOut)
	_, _, epIn, ok := interfaceWithEndpoint(dev, classMassStorage, xferBulk, usb.DirectionIn)
	if !ok {
		t.Fatal("no bulk-IN endpoint")
	}
	h := openInterface(t, dev, num)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	in, out := int(epIn.EndpointAddress), int(epOut.EndpointAddress)
	resetBulkOnly(t, h, num, in, out)
	for _, size := range []int{512, 1 << 20, 8 << 20, 512} {
		cdb := make([]byte, 10)
		cdb[0] = 0x28 // READ(10)
		binary.BigEndian.PutUint16(cdb[7:], uint16(size/512))
		if _, err := h.BulkTransfer(ctx, out, usb.DirectionOut, makeCBW(1, uint32(size), true, cdb)); err != nil {
			t.Fatalf("CBW: %v", err)
		}
		data := bytes.Repeat([]byte{0xaa}, size)
		start := time.Now()
		n, err := h.BulkTransfer(ctx, in, usb.DirectionIn, data)
		if err != nil || n != size {
			t.Fatalf("read of %d = (%d, %v)", size, n, err)
		}
		t.Logf("read %d bytes in %v", n, time.Since(start))
		if i := bytes.IndexFunc(data, func(r rune) bool { return r != 0 }); i >= 0 {
			t.Errorf("byte %d of a zeroed disk is not 0", i)
		}
		if n, err := h.BulkTransfer(ctx, in, usb.DirectionIn, make([]byte, 13)); err != nil || n != 13 {
			t.Fatalf("CSW = (%d, %v)", n, err)
		}
	}

	// Two large reads queued on the endpoint must take their data in order: the
	// first 1 MiB, then the status that follows a read of just that much.
	cdb := make([]byte, 10)
	cdb[0] = 0x28
	binary.BigEndian.PutUint16(cdb[7:], 2048)
	if _, err := h.BulkTransfer(ctx, out, usb.DirectionOut, makeCBW(2, 1<<20, true, cdb)); err != nil {
		t.Fatalf("CBW: %v", err)
	}
	first, err := h.SubmitBulk(in, usb.DirectionIn, make([]byte, 1<<20))
	if err != nil {
		t.Fatal(err)
	}
	csw := make([]byte, 100<<10)
	second, err := h.SubmitBulk(in, usb.DirectionIn, csw)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := first.Wait(ctx); err != nil || n != 1<<20 {
		t.Errorf("first queued read = (%d, %v)", n, err)
	}
	if n, err := second.Wait(ctx); err != nil || n != 13 || string(csw[:4]) != "USBS" {
		t.Errorf("second queued read = (%d, %v) %q, want the 13-byte status", n, err, csw[:4])
	}
}

// TestUnplugDuringTransfer removes the device under a pending transfer. It needs
// a keyboard with the QEMU id "kbd".
func TestUnplugDuringTransfer(t *testing.T) {
	dev, num, ep := requireKeyboard(t)
	h := openInterface(t, dev, num)
	tr, err := h.SubmitInterrupt(ep, usb.DirectionIn, make([]byte, 8))
	if err != nil {
		t.Fatal(err)
	}
	qmpCommand(t, map[string]any{"execute": "device_del", "arguments": map[string]any{"id": "kbd"}})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := tr.Wait(ctx); !errors.Is(err, usb.ErrNoDevice) {
		t.Errorf("transfer ended by an unplug = %v (%s), want ErrNoDevice", err, tr.Status())
	}
	if _, err := h.ProductString(ctx); !errors.Is(err, usb.ErrNoDevice) {
		t.Errorf("control transfer after an unplug = %v, want ErrNoDevice", err)
	}
	if err := h.Close(); err != nil {
		t.Errorf("Close after an unplug: %v", err)
	}
	if _, err := dev.Open(); !errors.Is(err, usb.ErrNoDevice) {
		t.Errorf("Open after an unplug = %v, want ErrNoDevice", err)
	}
}
