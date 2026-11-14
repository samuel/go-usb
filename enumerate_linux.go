package usb

import (
	"context"
	"errors"
	"os"
)

// enumerateDevices walks sysfs and builds the device tree.
func enumerateDevices(ctx context.Context) ([]*Device, error) {
	if _, err := os.Stat(sysfsRootPath); err == nil {
		return sysfsEnumerateDevices(ctx, sysfsRootPath)
	}
	// TODO: use /dev/bus/usb/...
	return nil, errors.New("usb: sysfs is required to be mounted at /sys")
}
