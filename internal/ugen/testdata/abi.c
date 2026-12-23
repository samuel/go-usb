/*
 * Emits the usb_ioctl.h ABI as Go compile-time assertions. generate.sh compiles
 * it to assembly for each architecture, so no FreeBSD host is needed. In each
 * entry the first argument is the Go expression that must equal the second.
 */
#include <sys/param.h>
#include <sys/ioccom.h>
#include <sys/filio.h>
#include <stddef.h>
#include <dev/usb/usb.h>
#include <dev/usb/usb_ioctl.h>
#include <dev/usb/usbdi.h>
#include <dev/usb/usb_freebsd.h>

/*
 * USB_FS_XFER_MAX and USB_SHORT_XFER_OK live in kernel-only headers that do not
 * compile here; generate.sh passes their values in after reading them.
 */

#define ENTRY(go, value) \
	__asm__ volatile("\n@ABI " go " @= %c0\n" :: "i"((unsigned long long)(unsigned long)(value)))
#define SIZE(go, c) ENTRY("unsafe.Sizeof(" go ")", sizeof(struct c))
#define OFF(go, gofield, c, field) \
	ENTRY("unsafe.Offsetof(" go "." gofield ")", offsetof(struct c, field))

void
abi(void)
{
	SIZE("DeviceInfo", usb_device_info);
	OFF("DeviceInfo", "ProductNo", usb_device_info, udi_productNo);
	OFF("DeviceInfo", "VendorNo", usb_device_info, udi_vendorNo);
	OFF("DeviceInfo", "ReleaseNo", usb_device_info, udi_releaseNo);
	OFF("DeviceInfo", "Power", usb_device_info, udi_power);
	OFF("DeviceInfo", "Bus", usb_device_info, udi_bus);
	OFF("DeviceInfo", "Addr", usb_device_info, udi_addr);
	OFF("DeviceInfo", "Index", usb_device_info, udi_index);
	OFF("DeviceInfo", "Class", usb_device_info, udi_class);
	OFF("DeviceInfo", "SubClass", usb_device_info, udi_subclass);
	OFF("DeviceInfo", "Protocol", usb_device_info, udi_protocol);
	OFF("DeviceInfo", "ConfigNo", usb_device_info, udi_config_no);
	OFF("DeviceInfo", "ConfigIndex", usb_device_info, udi_config_index);
	OFF("DeviceInfo", "Speed", usb_device_info, udi_speed);
	OFF("DeviceInfo", "Mode", usb_device_info, udi_mode);
	OFF("DeviceInfo", "NumPorts", usb_device_info, udi_nports);
	OFF("DeviceInfo", "HubAddr", usb_device_info, udi_hubaddr);
	OFF("DeviceInfo", "HubIndex", usb_device_info, udi_hubindex);
	OFF("DeviceInfo", "HubPort", usb_device_info, udi_hubport);
	OFF("DeviceInfo", "PowerMode", usb_device_info, udi_power_mode);
	OFF("DeviceInfo", "Suspended", usb_device_info, udi_suspended);
	OFF("DeviceInfo", "BusType", usb_device_info, udi_bustypeNo);
	OFF("DeviceInfo", "Product", usb_device_info, udi_product);
	OFF("DeviceInfo", "Vendor", usb_device_info, udi_vendor);
	OFF("DeviceInfo", "Serial", usb_device_info, udi_serial);
	OFF("DeviceInfo", "Release", usb_device_info, udi_release);

	SIZE("altInterface", usb_alt_interface);
	OFF("altInterface", "InterfaceIndex", usb_alt_interface, uai_interface_index);
	OFF("altInterface", "AltIndex", usb_alt_interface, uai_alt_index);

	SIZE("genDescriptor", usb_gen_descriptor);
	OFF("genDescriptor", "Data", usb_gen_descriptor, ugd_data);
	OFF("genDescriptor", "LangID", usb_gen_descriptor, ugd_lang_id);
	OFF("genDescriptor", "MaxLen", usb_gen_descriptor, ugd_maxlen);
	OFF("genDescriptor", "ActLen", usb_gen_descriptor, ugd_actlen);
	OFF("genDescriptor", "Offset", usb_gen_descriptor, ugd_offset);
	OFF("genDescriptor", "ConfigIndex", usb_gen_descriptor, ugd_config_index);
	OFF("genDescriptor", "StringIndex", usb_gen_descriptor, ugd_string_index);
	OFF("genDescriptor", "IfaceIndex", usb_gen_descriptor, ugd_iface_index);
	OFF("genDescriptor", "AltifIndex", usb_gen_descriptor, ugd_altif_index);
	OFF("genDescriptor", "EndptIndex", usb_gen_descriptor, ugd_endpt_index);
	OFF("genDescriptor", "ReportType", usb_gen_descriptor, ugd_report_type);

	SIZE("ctlRequest", usb_ctl_request);
	OFF("ctlRequest", "Data", usb_ctl_request, ucr_data);
	OFF("ctlRequest", "Flags", usb_ctl_request, ucr_flags);
	OFF("ctlRequest", "ActLen", usb_ctl_request, ucr_actlen);
	OFF("ctlRequest", "Addr", usb_ctl_request, ucr_addr);
	OFF("ctlRequest", "Request", usb_ctl_request, ucr_request);

	SIZE("fsEndpoint", usb_fs_endpoint);
	OFF("fsEndpoint", "Buffers", usb_fs_endpoint, ppBuffer);
	OFF("fsEndpoint", "Lengths", usb_fs_endpoint, pLength);
	OFF("fsEndpoint", "NumFrames", usb_fs_endpoint, nFrames);
	OFF("fsEndpoint", "ActualFrames", usb_fs_endpoint, aFrames);
	OFF("fsEndpoint", "Flags", usb_fs_endpoint, flags);
	OFF("fsEndpoint", "Timeout", usb_fs_endpoint, timeout);
	OFF("fsEndpoint", "IsocTimeComplete", usb_fs_endpoint, isoc_time_complete);
	OFF("fsEndpoint", "Status", usb_fs_endpoint, status);

	SIZE("fsInit", usb_fs_init);
	OFF("fsInit", "Endpoints", usb_fs_init, pEndpoints);
	OFF("fsInit", "EPIndexMax", usb_fs_init, ep_index_max);

	SIZE("fsOpen", usb_fs_open);
	OFF("fsOpen", "MaxBufSize", usb_fs_open, max_bufsize);
	OFF("fsOpen", "MaxFrames", usb_fs_open, max_frames);
	OFF("fsOpen", "MaxPacketLength", usb_fs_open, max_packet_length);
	OFF("fsOpen", "DevIndex", usb_fs_open, dev_index);
	OFF("fsOpen", "EPIndex", usb_fs_open, ep_index);
	OFF("fsOpen", "EPNo", usb_fs_open, ep_no);

	SIZE("fsOpenStream", usb_fs_open_stream);
	OFF("fsOpenStream", "fsOpen", usb_fs_open_stream, fs_open);
	OFF("fsOpenStream", "StreamID", usb_fs_open_stream, stream_id);

	ENTRY("reqDeviceEnumerate", USB_DEVICEENUMERATE);
	ENTRY("reqGetConfig", USB_GET_CONFIG);
	ENTRY("reqSetConfig", USB_SET_CONFIG);
	ENTRY("reqGetAltInterface", USB_GET_ALTINTERFACE);
	ENTRY("reqSetAltInterface", USB_SET_ALTINTERFACE);
	ENTRY("reqGetDeviceDesc", USB_GET_DEVICE_DESC);
	ENTRY("reqGetFullDesc", USB_GET_FULL_DESC);
	ENTRY("reqDoRequest", USB_DO_REQUEST);
	ENTRY("reqGetDeviceInfo", USB_GET_DEVICEINFO);
	ENTRY("reqGetIfaceDriver", USB_GET_IFACE_DRIVER);
	ENTRY("reqIfaceDriverDetach", USB_IFACE_DRIVER_DETACH);
	ENTRY("reqFSStart", USB_FS_START);
	ENTRY("reqFSStop", USB_FS_STOP);
	ENTRY("reqFSComplete", USB_FS_COMPLETE);
	ENTRY("reqFSInit", USB_FS_INIT);
	ENTRY("reqFSOpen", USB_FS_OPEN);
	ENTRY("reqFSClose", USB_FS_CLOSE);
	ENTRY("reqFSOpenStream", USB_FS_OPEN_STREAM);

	ENTRY("fsFlagSingleShortOK", USB_FS_FLAG_SINGLE_SHORT_OK);
	ENTRY("fsFlagMultiShortOK", USB_FS_FLAG_MULTI_SHORT_OK);

	ENTRY("SpeedVariable", USB_SPEED_VARIABLE);
	ENTRY("SpeedLow", USB_SPEED_LOW);
	ENTRY("SpeedFull", USB_SPEED_FULL);
	ENTRY("SpeedHigh", USB_SPEED_HIGH);
	ENTRY("SpeedSuper", USB_SPEED_SUPER);

	ENTRY("StatusCompleted", USB_ERR_NORMAL_COMPLETION);
	ENTRY("StatusCancelled", USB_ERR_CANCELLED);
	ENTRY("StatusIOError", USB_ERR_IOERROR);
	ENTRY("StatusTimeout", USB_ERR_TIMEOUT);
	ENTRY("StatusShortXfer", USB_ERR_SHORT_XFER);
	ENTRY("StatusStalled", USB_ERR_STALLED);

	ENTRY("MaxStreams", USB_MAX_EP_STREAMS - 1);
	ENTRY("MaxIsoFramesFS", USB_MAX_FS_ISOC_FRAMES_PER_XFER);
	ENTRY("MaxIsoFramesHS", USB_MAX_HS_ISOC_FRAMES_PER_XFER);
	ENTRY("maxSlots", FS_XFER_MAX);
	ENTRY("usbShortXferOK", SHORT_XFER_OK);
	ENTRY("unconfigIndex", USB_UNCONFIG_INDEX);
}
