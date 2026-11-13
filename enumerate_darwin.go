package usb

import (
	"context"

	"samuelks.com/usb/internal/iokit"
)

// enumerateDevices walks the IOUSB registry plane and builds the device tree.
func enumerateDevices(_ context.Context) ([]*Device, error) {
	roots, err := iokit.Enumerate()
	if err != nil {
		return nil, err
	}
	return buildDevices(roots), nil
}
