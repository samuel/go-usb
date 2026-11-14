package usb

import (
	"context"

	"samuelks.com/usb/internal/iokit"
)

// enumerateDevices reads the device tree from the IORegistry.
func enumerateDevices(_ context.Context) ([]*Device, error) {
	roots, err := iokit.Enumerate()
	if err != nil {
		return nil, err
	}
	return buildDevices(roots), nil
}
