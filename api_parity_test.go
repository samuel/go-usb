package usb

import (
	"context"
	"reflect"
	"testing"
)

// deviceHandleAPI is the full exported method set of DeviceHandle. Every OS
// backend must implement all of it, so code written against one compiles on
// the others.
type deviceHandleAPI interface {
	ActiveConfigDescriptor(ctx context.Context) (*ConfigurationDescriptor, error)
	ActiveConfiguration(ctx context.Context) (int, error)
	AllocDMABuffer(length int) ([]byte, error)
	AllocStreams(numStreams int, endpoints []int) (int, error)
	AttachKernelDriver(ctx context.Context, ifaceNum int) error
	BOSDescriptor(ctx context.Context) (*BOSDescriptor, error)
	BulkTransfer(ctx context.Context, endpoint int, dir Direction, data []byte) (int, error)
	Capabilities(ctx context.Context) (uint32, error)
	ClaimInterface(ctx context.Context, ifaceNum int) error
	ClaimPort(ctx context.Context, port int) error
	ClearHalt(ctx context.Context, endpoint int) error
	Close() error
	ConnectInfo(ctx context.Context) (ConnectInfo, error)
	ControlTransfer(ctx context.Context, requestType, request byte, value, index uint16, data []byte) (int, error)
	DetachKernelDriver(ctx context.Context, ifaceNum int) error
	DetachKernelDriverAndClaimInterface(ctx context.Context, ifaceNum int) error
	Device() *Device
	DropPrivileges(ctx context.Context, allowedInterfacesMask uint32) error
	FreeDMABuffer(b []byte) error
	FreeStreams(endpoints []int) error
	HubPortInfo(ctx context.Context) (HubPortInfo, error)
	InterruptTransfer(ctx context.Context, endpoint int, dir Direction, data []byte) (int, error)
	KernelDriver(ctx context.Context, ifaceNum int) (string, error)
	ManufacturerString(ctx context.Context) (string, error)
	ProductString(ctx context.Context) (string, error)
	ReleaseInterface(ctx context.Context, ifaceNum int) error
	ReleasePort(ctx context.Context, port int) error
	Reset(ctx context.Context) error
	ResetEndpoint(ctx context.Context, endpoint int) error
	SerialNumberString(ctx context.Context) (string, error)
	SetConfiguration(ctx context.Context, config int) error
	SetInterfaceAltSetting(ctx context.Context, ifaceNum, altSetting int) error
	Speed(ctx context.Context) (Speed, error)
	StringDescriptor(ctx context.Context, index uint8, langID uint16) (string, error)
	StringDescriptorASCII(ctx context.Context, index uint8) (string, error)
	SubmitBulk(endpoint int, dir Direction, buf []byte, opts ...SubmitOption) (*Transfer, error)
	SubmitBulkStream(endpoint int, dir Direction, streamID uint32, buf []byte) (*Transfer, error)
	SubmitInterrupt(endpoint int, dir Direction, buf []byte, opts ...SubmitOption) (*Transfer, error)
	SubmitIso(endpoint int, dir Direction, buf []byte, packetLengths []int) (*IsoTransfer, error)
}

// transferAPI is the full exported method set of Transfer.
type transferAPI interface {
	Cancel() error
	Done() <-chan struct{}
	Result() (int, error)
	Status() TransferStatus
	Wait(ctx context.Context) (int, error)
}

// isoTransferAPI is the full exported method set of IsoTransfer.
type isoTransferAPI interface {
	Cancel() error
	Done() <-chan struct{}
	PacketBuffer(i int) []byte
	Packets() []IsoPacket
	Status() TransferStatus
	Wait(ctx context.Context) error
}

var (
	_ deviceHandleAPI = (*DeviceHandle)(nil)
	_ transferAPI     = (*Transfer)(nil)
	_ isoTransferAPI  = (*IsoTransfer)(nil)
)

// TestAPIParity fails when a backend has an exported method the API interfaces
// do not list, so a method added on one OS is added to every other OS too. The
// assignments above fail to compile when a backend lacks a listed method.
func TestAPIParity(t *testing.T) {
	for _, c := range []struct {
		impl, api reflect.Type
	}{
		{reflect.TypeFor[*DeviceHandle](), reflect.TypeFor[deviceHandleAPI]()},
		{reflect.TypeFor[*Transfer](), reflect.TypeFor[transferAPI]()},
		{reflect.TypeFor[*IsoTransfer](), reflect.TypeFor[isoTransferAPI]()},
	} {
		for m := range c.impl.Methods() {
			if _, ok := c.api.MethodByName(m.Name); !ok {
				t.Errorf("%v.%s is not in %v; add it to every backend and to the interface", c.impl, m.Name, c.api)
			}
		}
	}
}
