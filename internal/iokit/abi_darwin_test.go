package iokit

import (
	"maps"
	"slices"
	"testing"
	"unsafe"
)

//go:generate sh testdata/gen_abi.sh

// checkGolden compares got against the golden table entry by entry, and
// requires got to cover every golden entry so a newly generated value is not
// silently unchecked.
func checkGolden[V comparable](t *testing.T, table string, golden, got map[string]V) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(golden)) {
		g, ok := got[name]
		if !ok {
			t.Errorf("%s[%s]: no Go value is checked against it", table, name)
			continue
		}
		if g != golden[name] {
			t.Errorf("%s[%s] = %v, header says %v", table, name, g, golden[name])
		}
	}
	for name := range got {
		if _, ok := golden[name]; !ok {
			t.Errorf("%s[%s]: missing from the golden table; regenerate it", table, name)
		}
	}
}

// TestABIGolden pins every vtable index, struct layout, and IOReturn code the
// package uses to the values compiled from the SDK headers by testdata/abi.c.
func TestABIGolden(t *testing.T) {
	checkGolden(t, "PlugInVtable", goldenPlugInVtable, map[string]int{
		"QueryInterface": vtQueryInterface,
		"Release":        vtRelease,
	})
	checkGolden(t, "DeviceVtable", goldenDeviceVtable, map[string]int{
		"CreateDeviceAsyncEventSource":  vtCreateDeviceAsyncEventSource,
		"USBDeviceOpen":                 vtUSBDeviceOpen,
		"USBDeviceClose":                vtUSBDeviceClose,
		"GetDeviceAddress":              vtGetDeviceAddress,
		"GetDeviceSpeed":                vtGetDeviceSpeed,
		"GetConfigurationDescriptorPtr": vtGetConfigurationDescriptorPtr,
		"GetConfiguration":              vtGetConfiguration,
		"SetConfiguration":              vtSetConfiguration,
		"ResetDevice":                   vtResetDevice,
		"CreateInterfaceIterator":       vtCreateInterfaceIterator,
		"DeviceRequestAsyncTO":          vtDeviceRequestAsyncTO,
		"USBDeviceAbortPipeZero":        vtUSBDeviceAbortPipeZero,
		"USBDeviceReEnumerate":          vtUSBDeviceReEnumerate,
	})
	checkGolden(t, "InterfaceVtable", goldenInterfaceVtable, map[string]int{
		"CreateInterfaceAsyncEventSource": vtCreateInterfaceAsyncEventSource,
		"USBInterfaceOpen":                vtUSBInterfaceOpen,
		"USBInterfaceClose":               vtUSBInterfaceClose,
		"GetInterfaceNumber":              vtGetInterfaceNumber,
		"GetNumEndpoints":                 vtGetNumEndpoints,
		"SetAlternateInterface":           vtSetAlternateIface,
		"GetBusFrameNumber":               vtGetBusFrameNumber,
		"GetPipeProperties":               vtGetPipeProperties,
		"AbortPipe":                       vtAbortPipe,
		"ResetPipe":                       vtResetPipe,
		"ClearPipeStall":                  vtClearPipeStall,
		"ClearPipeStallBothEnds":          vtClearPipeStallBothEnds,
		"ReadPipe":                        vtReadPipe,
		"WritePipe":                       vtWritePipe,
		"ReadPipeAsync":                   vtReadPipeAsync,
		"WritePipeAsync":                  vtWritePipeAsync,
		"ReadIsochPipeAsync":              vtReadIsochPipeAsync,
		"WriteIsochPipeAsync":             vtWriteIsochPipeAsync,
		"SupportsStreams":                 vtSupportsStreams,
		"CreateStreams":                   vtCreateStreams,
		"GetConfiguredStreams":            vtGetConfiguredStreams,
		"ReadStreamsPipeAsyncTO":          vtReadStreamsPipeAsyncTO,
		"WriteStreamsPipeAsyncTO":         vtWriteStreamsPipeAsyncTO,
		"AbortStreamsPipe":                vtAbortStreamsPipe,
	})

	var frame isocFrame
	var find ioUSBFindInterfaceRequest
	var req ioUSBDevRequestTO
	checkGolden(t, "StructSizes", goldenStructSizes, map[string]uintptr{
		"IOUSBIsocFrame":            unsafe.Sizeof(frame),
		"IOUSBFindInterfaceRequest": unsafe.Sizeof(find),
		"IOUSBDevRequestTO":         unsafe.Sizeof(req),
	})
	checkGolden(t, "FieldOffsets", goldenFieldOffsets, map[string]uintptr{
		"IOUSBIsocFrame.frStatus":                      unsafe.Offsetof(frame.frStatus),
		"IOUSBIsocFrame.frReqCount":                    unsafe.Offsetof(frame.frReqCount),
		"IOUSBIsocFrame.frActCount":                    unsafe.Offsetof(frame.frActCount),
		"IOUSBFindInterfaceRequest.bInterfaceClass":    unsafe.Offsetof(find.bInterfaceClass),
		"IOUSBFindInterfaceRequest.bInterfaceSubClass": unsafe.Offsetof(find.bInterfaceSubClass),
		"IOUSBFindInterfaceRequest.bInterfaceProtocol": unsafe.Offsetof(find.bInterfaceProtocol),
		"IOUSBFindInterfaceRequest.bAlternateSetting":  unsafe.Offsetof(find.bAlternateSetting),
		"IOUSBDevRequestTO.bmRequestType":              unsafe.Offsetof(req.bmRequestType),
		"IOUSBDevRequestTO.bRequest":                   unsafe.Offsetof(req.bRequest),
		"IOUSBDevRequestTO.wValue":                     unsafe.Offsetof(req.wValue),
		"IOUSBDevRequestTO.wIndex":                     unsafe.Offsetof(req.wIndex),
		"IOUSBDevRequestTO.wLength":                    unsafe.Offsetof(req.wLength),
		"IOUSBDevRequestTO.pData":                      unsafe.Offsetof(req.pData),
		"IOUSBDevRequestTO.wLenDone":                   unsafe.Offsetof(req.wLenDone),
		"IOUSBDevRequestTO.noDataTimeout":              unsafe.Offsetof(req.noDataTimeout),
		"IOUSBDevRequestTO.completionTimeout":          unsafe.Offsetof(req.completionTimeout),
	})

	checkGolden(t, "Options", goldenOptions, map[string]uint32{
		"kUSBReEnumerateCaptureDeviceMask": ReEnumerateCapture,
		"kUSBReEnumerateReleaseDeviceMask": ReEnumerateRelease,
	})

	checkGolden(t, "IOReturn", goldenIOReturn, map[string]uint32{
		"kIOReturnSuccess":          ReturnSuccess,
		"kIOReturnNoDevice":         ReturnNoDevice,
		"kIOReturnNotPrivileged":    ReturnNotPrivileged,
		"kIOReturnExclusiveAccess":  ReturnExclusiveAccess,
		"kIOReturnBusy":             ReturnBusy,
		"kIOReturnNotPermitted":     ReturnNotPermitted,
		"kIOReturnTimeout":          ReturnTimeout,
		"kIOReturnUnderrun":         ReturnUnderrun,
		"kIOReturnOverrun":          ReturnOverrun,
		"kIOReturnAborted":          ReturnAborted,
		"kIOReturnNotResponding":    ReturnNotResponding,
		"kIOUSBPipeStalled":         USBPipeStalled,
		"kUSBHostReturnPipeStalled": USBHostPipeStalled,
		"kIOUSBTransactionTimeout":  USBTransactionTimeout,
		"kIOUSBTransactionReturned": USBTransactionReturned,
	})
}
