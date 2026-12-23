//go:build freebsd

package ugen

import (
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Device is an open ugen device node. Interfaces, alternate settings, and
// configurations are addressed by index, their position in the descriptors,
// not by number.
//
// Its methods must not be called concurrently, except Cancel.
type Device struct {
	path string
	fd   int
	eng  *engine // nil until the first submit, and after StopTransfers
	// controlReady is set once syncControl has run, and cleared when a kernel
	// driver may have used endpoint zero and detached since.
	controlReady bool
}

// Open opens the device node at path. Without write permission it falls back
// to a read-only open, on which only the queries work, if readOnlyOK is set.
func Open(path string, readOnlyOK bool) (*Device, error) {
	fd, err := openNode(path, unix.O_RDWR)
	if readOnlyOK && (errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM)) {
		fd, err = openNode(path, unix.O_RDONLY)
	}
	if err != nil {
		return nil, err
	}
	return &Device{path: path, fd: fd}, nil
}

// sysOpen is a variable so tests can substitute a fake.
var sysOpen = func(path string, flags int) (int, error) {
	return unix.Open(path, flags|unix.O_CLOEXEC, 0)
}

// openNode opens a device node, retrying the spurious ENXIO a signal causes;
// see ioctl.
func openNode(path string, flags int) (int, error) {
	var err error
	for range ioctlAttempts {
		var fd int
		fd, err = sysOpen(path, flags)
		if err == nil {
			return fd, nil
		}
		if err == unix.ENOENT {
			err = unix.ENXIO // no such node: the device is gone
			break
		}
		if err != unix.ENXIO && err != unix.EINTR {
			break
		}
	}
	return -1, Errno(err)
}

// Close ends every transfer in flight and closes the device.
func (d *Device) Close() error {
	d.StopTransfers()
	err := unix.Close(d.fd)
	d.fd = -1
	if err == unix.ENXIO { // the device is gone; the descriptor is closed
		return nil
	}
	return err
}

// Info returns the kernel's description of the device.
func (d *Device) Info() (DeviceInfo, error) {
	var info DeviceInfo
	err := ioctl(d.fd, reqGetDeviceInfo, unsafe.Pointer(&info))
	return info, err
}

// DeviceDescriptor returns the raw 18-byte device descriptor.
func (d *Device) DeviceDescriptor() ([]byte, error) {
	var b [18]byte
	err := ioctl(d.fd, reqGetDeviceDesc, unsafe.Pointer(&b))
	return b[:], err
}

// ConfigDescriptor returns the raw configuration descriptor at index, with
// everything it contains. The kernel caches the active one and reads the others
// from the device.
func (d *Device) ConfigDescriptor(index uint8) ([]byte, error) {
	buf := make([]byte, 1024)
	for {
		escapeToHeap(buf)
		g := genDescriptor{
			Data:        uintptr(unsafe.Pointer(&buf[0])),
			MaxLen:      uint16(len(buf)),
			ConfigIndex: index,
		}
		err := ioctl(d.fd, reqGetFullDesc, unsafe.Pointer(&g))
		runtime.KeepAlive(buf)
		if err != nil {
			return nil, err
		}
		if g.ActLen < 4 {
			return nil, fmt.Errorf("usb: short configuration descriptor: %d bytes", g.ActLen)
		}
		total := int(binary.LittleEndian.Uint16(buf[2:]))
		if total <= len(buf) {
			return buf[:min(total, int(g.ActLen))], nil
		}
		buf = make([]byte, total)
	}
}

// InterfaceDriver returns the name and unit of the kernel driver attached to an
// interface, such as "ukbd0", or "" if there is none.
func (d *Device) InterfaceDriver(iface uint8) (string, error) {
	buf := make([]byte, 256)
	escapeToHeap(buf)
	g := genDescriptor{
		Data:       uintptr(unsafe.Pointer(&buf[0])),
		MaxLen:     uint16(len(buf)),
		IfaceIndex: iface,
	}
	err := ioctl(d.fd, reqGetIfaceDriver, unsafe.Pointer(&g))
	runtime.KeepAlive(buf)
	if err != nil {
		return "", err
	}
	// The kernel appends the device's description: "ukbd0: <...>".
	name, _, _ := strings.Cut(unix.ByteSliceToString(buf), ":")
	return name, nil
}

// DetachInterfaceDriver detaches the kernel driver from an interface. It needs
// root.
func (d *Device) DetachInterfaceDriver(iface uint8) error {
	d.controlReady = false
	v := int32(iface)
	return ioctl(d.fd, reqIfaceDriverDetach, unsafe.Pointer(&v))
}

// AltSetting returns the index of an interface's current alternate setting.
func (d *Device) AltSetting(iface uint8) (uint8, error) {
	a := altInterface{InterfaceIndex: iface}
	err := ioctl(d.fd, reqGetAltInterface, unsafe.Pointer(&a))
	return a.AltIndex, err
}

// SetAltSetting selects an interface's alternate setting by index. The kernel
// then attaches a driver to the interface if one matches, even when the setting
// does not change.
//
// The caller ends the interface's transfers first. For interface 0 that is
// every transfer: the kernel ties the engine's descriptor to it and destroys
// the descriptor.
func (d *Device) SetAltSetting(iface, alt uint8) error {
	d.controlReady = false
	a := altInterface{InterfaceIndex: iface, AltIndex: alt}
	return ioctl(d.fd, reqSetAltInterface, unsafe.Pointer(&a))
}

// configTimeout bounds how long SetConfig waits for the kernel's USB thread to
// apply a configuration.
const configTimeout = 5 * time.Second

// SetConfig selects a configuration by index, or none if index is negative, and
// waits for it to take effect. The kernel then attaches drivers to the new
// interfaces. The caller stops transfers first.
func (d *Device) SetConfig(index int) error {
	d.controlReady = false
	v := int32(index)
	if index < 0 {
		v = unconfigIndex
	}
	if err := ioctl(d.fd, reqSetConfig, unsafe.Pointer(&v)); err != nil {
		return err
	}
	// The ioctl only queues the change, and a failure to apply it leaves the
	// device unconfigured.
	for deadline := time.Now().Add(configTimeout); ; time.Sleep(5 * time.Millisecond) {
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.ConfigIndex == uint8(v) {
			return nil
		}
		if info.ConfigIndex == unconfigIndex || time.Now().After(deadline) {
			return fmt.Errorf("usb: device did not accept configuration index %d", index)
		}
	}
}

// Reset re-enumerates the device and waits for it to come back in its first
// configuration, with kernel drivers attached. It needs root. The caller stops
// transfers first.
func (d *Device) Reset() error {
	d.controlReady = false
	var v int32
	return ioctl(d.fd, reqDeviceEnumerate, unsafe.Pointer(&v))
}

// Request performs a control transfer on endpoint zero without the transfer
// engine, for enumeration. The kernel bounds it with its own timeout.
func (d *Device) Request(requestType, request byte, value, index uint16, data []byte) (int, error) {
	r := ctlRequest{Flags: usbShortXferOK, Request: SetupPacket(requestType, request, value, index, uint16(len(data)))}
	if len(data) != 0 {
		escapeToHeap(data)
		r.Data = uintptr(unsafe.Pointer(&data[0]))
	}
	err := ioctl(d.fd, reqDoRequest, unsafe.Pointer(&r))
	runtime.KeepAlive(data)
	return int(r.ActLen), err
}

// getStatus runs a GET_STATUS request, for its effect on the controller only.
func (d *Device) getStatus() {
	_, _ = d.Request(0x80, 0, 0, 0, make([]byte, 2)) // the outcome does not matter
}

// SetupPacket encodes a control transfer's setup packet.
func SetupPacket(requestType, request byte, value, index, length uint16) [8]byte {
	b := [8]byte{requestType, request}
	binary.LittleEndian.PutUint16(b[2:], value)
	binary.LittleEndian.PutUint16(b[4:], index)
	binary.LittleEndian.PutUint16(b[6:], length)
	return b
}

// Submit starts a transfer, starting the engine if it is not running. See
// Transfer.
//
// Another process that reconfigures the device can destroy the engine's
// descriptor, ending the transfers in flight on it. Submit then starts a new
// engine.
func (d *Device) Submit(t *Transfer) error {
	if t.Endpoint == 0 && !d.controlReady {
		if err := d.syncControl(); err != nil {
			return err
		}
		d.controlReady = true
	}
	return d.submit(t)
}

// syncControlTimeout is long enough for a GET_STATUS request, which a device
// answers within 50 ms.
const syncControlTimeout = 100 * time.Millisecond

// syncControl makes sure that the controller runs control transfers. A kernel
// driver, or another process, that used endpoint zero and is gone can leave
// QEMU's xHCI ignoring the next one; see parkControl. So it runs one that does
// not matter, and cancels it if it hangs, which resets the endpoint.
func (d *Device) syncControl() error {
	done := make(chan struct{})
	setup := SetupPacket(0x80, 0, 0, 0, 2) // GET_STATUS of the device
	t := &Transfer{Buffers: [][]byte{setup[:], make([]byte, 2)}, Complete: func(Result) { close(done) }}
	if err := d.submit(t); err != nil {
		return err
	}
	select {
	case <-done:
	case <-time.After(syncControlTimeout):
		if err := d.Cancel(t); err != nil {
			slog.Debug("usb: failed to cancel a control transfer", "err", err)
		}
		<-done
	}
	return nil
}

func (d *Device) submit(t *Transfer) error {
	for attempt := 0; ; attempt++ {
		if d.eng == nil {
			eng, err := newEngine(d.path, func() bool { return connected(d.fd) }, d.getStatus)
			if err != nil {
				return err
			}
			d.eng = eng
		}
		err := d.eng.submit(t)
		if err != errDestroyed || attempt > 0 {
			return err
		}
		d.StopTransfers()
	}
}

// Cancel asks the kernel to cancel a submitted transfer, which then completes
// with StatusCancelled unless it finished first. It does nothing for a transfer
// that has completed, and may be called concurrently with any other method.
func (d *Device) Cancel(t *Transfer) error { return t.eng.cancel(t) }

// StopEndpoints ends every transfer on the given endpoint addresses, completing
// those still in flight with StatusCancelled before it returns.
func (d *Device) StopEndpoints(endpoints []uint8) {
	if d.eng != nil {
		d.eng.stopEndpoints(endpoints)
	}
}

// StopTransfers ends every transfer on the device, completing those still in
// flight with StatusCancelled before it returns. A later Submit starts over.
func (d *Device) StopTransfers() {
	if d.eng != nil {
		d.eng.stop()
		d.eng = nil
		d.controlReady = false
	}
}
