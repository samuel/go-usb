//go:build !linux && !darwin

package main

import (
	"context"
	"log"

	"samuelks.com/usb"
)

// inspect is a placeholder on platforms without device-open support. Enumeration,
// and so the default listing and -t and -v, works everywhere.
func inspect(_ context.Context, _ *usb.Context, vidStr, pidStr string) {
	log.Printf("opening a device (%s:%s) is not yet supported on this platform; enumeration only", vidStr, pidStr)
}
