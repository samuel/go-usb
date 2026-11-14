package usb

import (
	"samuelks.com/usb/internal/iokit"
)

// ioDevice is the IOUSBLib device a DeviceHandle drives. The handle opens it
// through openDevice; tests replace that with a fake.
type ioDevice interface {
	Opened() bool
	Close() error
	OpenInterface(number int) (ioInterface, error)
	// EnsureInterfaceAsync starts the async run loop and adds in's event
	// source to it. in came from this device's OpenInterface.
	EnsureInterfaceAsync(in ioInterface) error
	SubmitControl(requestType, request byte, value, index uint16, data []byte, timeoutMs uint32, done func(result uint32, n int)) (iokit.CompletionID, error)
	AbortControl() error
	GetConfiguration() (uint8, error)
	SetConfiguration(cfg uint8) error
	Reset() error
	Speed() (uint8, error)
	Address() (uint16, error)
	InterfaceOwner(ifaceNum int) (string, error)
	// HubPorts returns the address attached to each port, by port number - 1.
	HubPorts() ([]uint8, error)
	// EntryID identifies the device object; it changes on re-enumeration.
	EntryID() uint64
	ReEnumerate(options uint32) error
}

// ioInterface is a claimed IOUSBLib interface.
type ioInterface interface {
	Number() int
	Close() error
	HasEndpoint(endpoint uint8) bool
	ClearHalt(endpoint uint8) error
	ResetEndpoint(endpoint uint8) error
	SetAlternate(alt int) error
	SubmitRead(endpoint uint8, buf []byte, done func(result uint32, n int)) (iokit.CompletionID, error)
	SubmitWrite(endpoint uint8, buf []byte, done func(result uint32, n int)) (iokit.CompletionID, error)
	AbortPipe(endpoint uint8) error
	BusFrameNumber() (uint64, error)
	SubmitIsoch(endpoint uint8, buf []byte, frameStart uint64, reqLengths []int, done func(result uint32, packets []iokit.IsoResult)) (iokit.CompletionID, error)
	SupportsStreams(endpoint uint8) (uint32, error)
	CreateStreams(endpoint uint8, n uint32) error
	ConfiguredStreams(endpoint uint8) (uint32, error)
	SubmitStreamRead(endpoint uint8, streamID uint32, buf []byte, done func(result uint32, n int)) (iokit.CompletionID, error)
	SubmitStreamWrite(endpoint uint8, streamID uint32, buf []byte, done func(result uint32, n int)) (iokit.CompletionID, error)
	AbortStreams(endpoint uint8, streamID uint32) error
}

// openDevice opens the device with the given locationID.
var openDevice = func(locationID uint32) (ioDevice, error) {
	d, err := iokit.OpenDevice(locationID)
	if err != nil {
		return nil, err
	}
	return iokitDevice{d}, nil
}

// iokitDevice adapts *iokit.Device, whose interface methods take and return
// the concrete *iokit.Interface, to ioDevice.
type iokitDevice struct{ *iokit.Device }

func (d iokitDevice) OpenInterface(number int) (ioInterface, error) {
	in, err := d.Device.OpenInterface(number)
	if err != nil {
		return nil, err // not a typed-nil ioInterface
	}
	return in, nil
}

func (d iokitDevice) EnsureInterfaceAsync(in ioInterface) error {
	return d.Device.EnsureInterfaceAsync(in.(*iokit.Interface))
}

var _ ioInterface = (*iokit.Interface)(nil)
