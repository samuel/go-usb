//go:build linux

package usbfs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
	"samuelks.com/usb/internal/usberr"
)

// USBFSSpeed is a device speed as USBDEVFS_GET_SPEED reports it (the kernel's
// enum usb_device_speed).
type USBFSSpeed int

const (
	USBFSSpeedUnknown   USBFSSpeed = 0
	USBFSSpeedLow       USBFSSpeed = 1
	USBFSSpeedFull      USBFSSpeed = 2
	USBFSSpeedHigh      USBFSSpeed = 3
	USBFSSpeedWireless  USBFSSpeed = 4
	USBFSSpeedSuper     USBFSSpeed = 5
	USBFSSpeedSuperPlus USBFSSpeed = 6
)

// usbfsCtrlTransfer mirrors the kernel struct usbdevfs_ctrltransfer. The setup
// fields are described at https://www.beyondlogic.org/usbnutshell/usb6.shtml.
type usbfsCtrlTransfer struct {
	// RequestType is bmRequestType: bit 7 the direction (1 = device to host),
	// bits 6-5 the type (standard, class, vendor), bits 4-0 the recipient
	// (device, interface, endpoint, other).
	RequestType byte
	Request     byte
	Value       uint16
	Index       uint16
	Length      uint16
	TimeoutMs   uint32
	Data        uintptr
}

// usbfsIoctl proxies an ioctl to the driver bound to an interface.
type usbfsIoctl struct {
	// Iface is the interface number; negative values are reserved.
	Iface int32
	// Code must encode the size and direction of Data, as Ioctlnum does.
	Code uint32
	Data uintptr
}

// DeviceDesc is an open usbfs device node.
type DeviceDesc struct {
	// fd is the raw file descriptor for the usbfs device node, owned directly
	// rather than through an *os.File so it is not registered with the Go
	// runtime netpoller: the async event loop adds it to its own epoll instance,
	// and os.File.Fd would flip it to blocking mode.
	fd int

	asyncOnce     sync.Once
	asyncStartErr error // recorded once so a retry reports it, never a false nil
	epfd, evfd    int
	pollerDone    chan struct{}

	amu        sync.Mutex
	completion func(*URB)
	inflight   map[*URB]struct{}
	closing    bool // no new submits
	// disconnected is set once the poller has reaped every URB the kernel will
	// return after a disconnect. The kernel then owns no URB, so nothing may be
	// discarded or reaped again.
	disconnected bool
}

// OpenDevice opens the usbfs device node at path. A missing node, the device
// having gone, reports usb's ErrNoDevice; a permission failure, ErrAccess.
func OpenDevice(path string) (*DeviceDesc, error) {
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil, &errnoError{errno: unix.ENOENT, sentinel: usberr.ErrNoDevice}
	}
	if err != nil {
		return nil, Errno(err)
	}
	return &DeviceDesc{
		fd:       fd,
		epfd:     -1,
		evfd:     -1,
		inflight: map[*URB]struct{}{},
	}, nil
}

// Close stops the event loop, closes the device, and then completes any URB
// still in flight with -ECONNRESET. Closing the fd first matters: on release
// the kernel kills and frees every remaining URB without touching user memory,
// so only then may the URBs and their buffers, which may be DMA memory from
// MmapBuffer, be handed back to their owners.
func (d *DeviceDesc) Close() error {
	d.stopAsync()
	err := unix.Close(d.fd)
	d.failInflight(-int32(unix.ECONNRESET))
	return err
}

// usbfsCapability is a USBDEVFS_CAP_* flag returned by Capabilities.
//
//nolint:unused // full reference set of USBDEVFS_CAP_* flags
type usbfsCapability uint32

//nolint:unused // full reference set of USBDEVFS_CAP_* flags
const (
	usbfsCapabilityZeroPacket          usbfsCapability = 0x01
	usbfsCapabilityBulkContinuation    usbfsCapability = 0x02
	usbfsCapabilityNoPacketSizeLim     usbfsCapability = 0x04
	usbfsCapabilityBulkScatterGather   usbfsCapability = 0x08
	usbfsCapabilityReapAfterDisconnect usbfsCapability = 0x10
)

// Capabilities returns the USBDEVFS_CAP_* bits the kernel supports for the
// device.
func (d *DeviceDesc) Capabilities(ctx context.Context) (uint32, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var caps uint32
	_, err := ioctl(d.fd, USBDEVFS_GET_CAPABILITIES, unsafe.Pointer(&caps))
	if err != nil {
		return 0, fmt.Errorf("usb: failed to get capabilities: %w", err)
	}
	return caps, nil
}

// Speed returns the device's negotiated speed.
func (d *DeviceDesc) Speed(ctx context.Context) (USBFSSpeed, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	r, err := ioctl(d.fd, USBDEVFS_GET_SPEED, nil)
	if err != nil {
		return 0, fmt.Errorf("usb: failed to get speed: %w", err)
	}
	return USBFSSpeed(r), nil
}

const maxDriverNameLength = 255

type getDriverS struct {
	Interface uint32
	Driver    [maxDriverNameLength + 1]byte
}

// Driver returns the name of the kernel driver bound to interface ifno, or ""
// if none is.
func (d *DeviceDesc) Driver(ifno int) (string, error) {
	drv := getDriverS{
		Interface: uint32(ifno),
	}
	_, err := ioctl(d.fd, USBDEVFS_GETDRIVER, unsafe.Pointer(&drv))
	if errors.Is(err, unix.ENODATA) { // no driver bound
		return "", nil
	} else if err != nil {
		return "", fmt.Errorf("usb: failed to get driver: %w", err)
	}
	// drv.Driver is a fixed-size NUL-padded C string.
	name := drv.Driver[:]
	if i := bytes.IndexByte(name, 0); i >= 0 {
		name = name[:i]
	}
	return string(name), nil
}

const (
	usbReqTypeEndpointOut = 0x00
	usbReqTypeEndpointIn  = 0x80
)

// The standard USB device request codes (bRequest).
//
//nolint:unused // full reference set of standard requests
const (
	usbReqGetStatus        = 0x00
	usbReqClearFeature     = 0x01
	usbReqSetFeature       = 0x03
	usbReqSetAddress       = 0x05
	usbReqGetDescriptor    = 0x06
	usbReqSetDescriptor    = 0x07
	usbReqGetConfiguration = 0x08
	usbReqSetConfiguration = 0x09
	usbReqGetInterface     = 0x0a
	usbReqSetInterface     = 0x0b
	usbReqSynchFrame       = 0x0c
	usbReqSetSel           = 0x30
	usbReqSetIsochDelay    = 0x31
)

// effectiveTimeoutMs returns the milliseconds remaining until ctx's deadline, or
// 0 when ctx has no deadline, which the kernel reads as "wait indefinitely". The
// result is clamped to [1, MaxUint32], computed in int64 so a distant deadline
// neither overflows a 32-bit int nor wraps to 0, and an imminent one is never
// mistaken for 0.
func effectiveTimeoutMs(ctx context.Context) uint32 {
	deadline, ok := ctx.Deadline()
	if !ok {
		return 0
	}
	return uint32(min(max(time.Until(deadline).Milliseconds(), 1), math.MaxUint32))
}

// maxControlLength is the largest data stage a control transfer can carry: its
// length travels in the 16-bit wLength field.
const maxControlLength = 0xFFFF

// ControlTransfer performs a synchronous control transfer on endpoint zero and
// returns the number of bytes transferred. data carries the payload in both
// directions, distinguished by the direction bit in requestType. The transfer is
// bounded by ctx's deadline, if any.
func (d *DeviceDesc) ControlTransfer(ctx context.Context, requestType, request byte, value, index uint16, data []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(data) > maxControlLength {
		return 0, fmt.Errorf("usb: control data length %d exceeds wLength max %d", len(data), maxControlLength)
	}

	// The kernel reads data's address from the struct, so data must be on the
	// heap; see the package documentation.
	escapeToHeap(data)
	var dataPtr uintptr
	if len(data) != 0 {
		dataPtr = uintptr(unsafe.Pointer(&data[0]))
	}
	r, err := ioctl(d.fd, USBDEVFS_CONTROL, unsafe.Pointer(&usbfsCtrlTransfer{
		RequestType: requestType,
		Request:     request,
		Value:       value,
		Index:       index,
		Length:      uint16(len(data)),
		TimeoutMs:   effectiveTimeoutMs(ctx),
		Data:        dataPtr,
	}))
	runtime.KeepAlive(data)
	if err != nil {
		return 0, err
	}
	return r, nil
}

// ActiveConfig returns the device's current bConfigurationValue, read with a
// GET_CONFIGURATION request.
func (d *DeviceDesc) ActiveConfig(ctx context.Context) (int, error) {
	var activeConfig [1]byte
	_, err := d.ControlTransfer(ctx, usbReqTypeEndpointIn, usbReqGetConfiguration, 0, 0, activeConfig[:])
	return int(activeConfig[0]), err
}

// ClaimInterface claims an interface that no other kernel driver has claimed.
// The claim is released by ReleaseInterface or by closing the device. Using an
// endpoint of an unclaimed, unbound interface claims it implicitly.
func (d *DeviceDesc) ClaimInterface(ctx context.Context, ifaceNum int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ifno := int32(ifaceNum)
	_, err := ioctl(d.fd, USBDEVFS_CLAIMINTERFACE, unsafe.Pointer(&ifno))
	runtime.KeepAlive(&ifno)
	if err != nil {
		return fmt.Errorf("usb: failed to claim interface %d: %w", ifaceNum, err)
	}
	return nil
}

// ReleaseInterface releases an interface claimed with ClaimInterface.
func (d *DeviceDesc) ReleaseInterface(ctx context.Context, ifaceNum int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ifno := int32(ifaceNum)
	_, err := ioctl(d.fd, USBDEVFS_RELEASEINTERFACE, unsafe.Pointer(&ifno))
	runtime.KeepAlive(&ifno)
	if err != nil {
		return fmt.Errorf("usb: failed to release interface %d: %w", ifaceNum, err)
	}
	return nil
}

type usbfsSetInterface struct {
	Iface      uint32
	AltSetting uint32
}

// SetInterfaceAlt sets the alternate setting for an interface.
func (d *DeviceDesc) SetInterfaceAlt(iface, altsetting int) error {
	setinf := usbfsSetInterface{
		Iface:      uint32(iface),
		AltSetting: uint32(altsetting),
	}
	_, err := ioctl(d.fd, USBDEVFS_SETINTERFACE, unsafe.Pointer(&setinf))
	runtime.KeepAlive(&setinf)
	if err != nil {
		return fmt.Errorf("usb: failed to set interface %d to alt setting %d: %w", iface, altsetting, err)
	}
	return nil
}

// SetConfiguration selects the active configuration by its bConfigurationValue.
func (d *DeviceDesc) SetConfiguration(ctx context.Context, config int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cfg := uint32(config)
	if _, err := ioctl(d.fd, USBDEVFS_SETCONFIGURATION, unsafe.Pointer(&cfg)); err != nil {
		return fmt.Errorf("usb: failed to set configuration %d: %w", config, err)
	}
	runtime.KeepAlive(&cfg)
	return nil
}

type usbfsDisconnectClaim struct {
	Iface  uint32
	Flags  uint32
	Driver [maxDriverNameLength + 1]byte
}

// DetachKernelDriverAndClaimInterface detaches any bound driver other than
// usbfs and claims the interface in one ioctl, falling back to detachThenClaim
// on kernels before 3.12.
func (d *DeviceDesc) DetachKernelDriverAndClaimInterface(ctx context.Context, ifaceNum int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	claim := usbfsDisconnectClaim{
		Iface: uint32(ifaceNum),
		Flags: 0x02, // USBFS_DISCONNECT_CLAIM_EXCEPT_DRIVER
	}
	copy(claim.Driver[:], "usbfs")
	_, err := ioctl(d.fd, USBDEVFS_DISCONNECT_CLAIM, unsafe.Pointer(&claim))
	runtime.KeepAlive(&claim)
	if errors.Is(err, unix.ENOTTY) {
		// Kernels before 3.12 lack the ioctl.
		return d.detachThenClaim(ctx, ifaceNum)
	}
	if err != nil {
		return fmt.Errorf("usb: failed to detach and claim: %w", err)
	}
	return nil
}

// detachThenClaim does what USBDEVFS_DISCONNECT_CLAIM does, in two steps: it
// detaches any bound driver other than usbfs and claims the interface. Unlike
// the single ioctl, a driver can rebind in between, making the claim fail.
func (d *DeviceDesc) detachThenClaim(ctx context.Context, ifaceNum int) error {
	driver, err := d.Driver(ifaceNum)
	if err != nil {
		return err
	}
	switch driver {
	case "":
	case "usbfs": // usbfs already holds it; EXCEPT_DRIVER reports EBUSY here too
		return fmt.Errorf("usb: failed to detach and claim interface %d: %w", ifaceNum, Errno(unix.EBUSY))
	default:
		// ENODATA means the driver unbound on its own meanwhile.
		if err := d.DetachKernelDriver(ctx, ifaceNum); err != nil && !errors.Is(err, unix.ENODATA) {
			return err
		}
	}
	return d.ClaimInterface(ctx, ifaceNum)
}

// AttachKernelDriver asks the kernel to bind a matching driver to the
// interface (USBDEVFS_CONNECT), the inverse of DetachKernelDriver.
func (d *DeviceDesc) AttachKernelDriver(ctx context.Context, ifaceNum int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	command := usbfsIoctl{
		Iface: int32(ifaceNum),
		Code:  uint32(USBDEVFS_CONNECT),
		Data:  0,
	}
	_, err := ioctl(d.fd, USBDEVFS_IOCTL, unsafe.Pointer(&command))
	runtime.KeepAlive(&command)
	if err != nil {
		return fmt.Errorf("usb: failed to attach kernel driver to interface %d: %w", ifaceNum, err)
	}
	return nil
}

type usbfsBulkTransfer struct {
	Endpoint  uint32
	Length    uint32
	TimeoutMs uint32
	Data      uintptr
}

// Direction is the transfer direction bit of an endpoint address.
type Direction int

const (
	DirectionOut Direction = 0x00
	DirectionIn  Direction = 0x80
)

// BulkTransfer performs a synchronous transfer on the given endpoint and returns
// the number of bytes transferred. It also serves interrupt endpoints: the kernel
// inspects the endpoint descriptor and submits an interrupt URB when appropriate.
// The transfer is bounded by ctx's deadline, if any.
func (d *DeviceDesc) BulkTransfer(ctx context.Context, ep int, dir Direction, data []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	// The kernel reads data's address from the struct, so data must be on the
	// heap; see the package documentation.
	escapeToHeap(data)
	var dataPtr uintptr
	if len(data) != 0 {
		dataPtr = uintptr(unsafe.Pointer(&data[0]))
	}
	tx := &usbfsBulkTransfer{
		Endpoint:  uint32(ep) | uint32(dir),
		Length:    uint32(len(data)),
		TimeoutMs: effectiveTimeoutMs(ctx),
		Data:      dataPtr,
	}
	r, err := ioctl(d.fd, USBDEVFS_BULK, unsafe.Pointer(tx))
	runtime.KeepAlive(data)
	if err != nil {
		return 0, err
	}
	return r, nil
}

// ClearHalt clears a halt condition on a stalled endpoint and resets its data
// toggle, by issuing CLEAR_FEATURE ENDPOINT_HALT.
func (d *DeviceDesc) ClearHalt(ctx context.Context, endpoint int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ep := uint32(endpoint)
	if _, err := ioctl(d.fd, USBDEVFS_CLEAR_HALT, unsafe.Pointer(&ep)); err != nil {
		return fmt.Errorf("usb: failed to clear halt on endpoint %#x: %w", endpoint, err)
	}
	runtime.KeepAlive(&ep)
	return nil
}

// ResetEndpoint resets the host-side state of an endpoint, such as its data
// toggle, without issuing a request to the device. It does not clear a
// device-side halt; use ClearHalt for that.
func (d *DeviceDesc) ResetEndpoint(ctx context.Context, endpoint int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ep := uint32(endpoint)
	if _, err := ioctl(d.fd, USBDEVFS_RESETEP, unsafe.Pointer(&ep)); err != nil {
		return fmt.Errorf("usb: failed to reset endpoint %#x: %w", endpoint, err)
	}
	runtime.KeepAlive(&ep)
	return nil
}
