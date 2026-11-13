package main

import (
	"context"
	"fmt"
	"log"

	"samuelks.com/usb"
)

// inspect opens the device matching vid and pid and prints read-only details read
// over control transfers, performing no data transfers.
func inspect(ctx context.Context, usbCtx *usb.Context, vidStr, pidStr string) {
	vid, err := parseHex(vidStr, 16, 16)
	if err != nil {
		log.Fatalf("invalid -vid %q: %v", vidStr, err)
	}
	pid, err := parseHex(pidStr, 16, 16)
	if err != nil {
		log.Fatalf("invalid -pid %q: %v", pidStr, err)
	}

	h, err := usbCtx.OpenDeviceWithVIDPID(ctx, uint16(vid), uint16(pid))
	if err != nil {
		log.Fatalf("Failed to open %04x:%04x: %s", vid, pid, err)
	}
	defer func() {
		if err := h.Close(); err != nil {
			log.Printf("close: %v", err)
		}
	}()

	var dd [18]byte
	if n, err := h.ControlTransfer(ctx, 0x80, 0x06, 0x0100, 0, dd[:]); err != nil {
		log.Fatalf("read device descriptor: %v", err)
	} else if n < 18 {
		log.Fatalf("short device descriptor: %d bytes", n)
	}
	bcdUSB := uint16(dd[2]) | uint16(dd[3])<<8
	fmt.Printf("Device descriptor: USB %x.%02x, class %02x/%02x/%02x, maxPacket0 %d\n",
		bcdUSB>>8, bcdUSB&0xff, dd[4], dd[5], dd[6], dd[7])

	if cfg, err := h.ActiveConfiguration(ctx); err != nil {
		log.Printf("active config: %v", err)
	} else {
		fmt.Printf("Active configuration: %d\n", cfg)
	}

	// String descriptor indices: iManufacturer, iProduct, iSerialNumber.
	for _, s := range []struct {
		label string
		index uint8
	}{{"Manufacturer", dd[14]}, {"Product", dd[15]}, {"Serial", dd[16]}} {
		if s.index == 0 {
			continue
		}
		str, err := h.StringDescriptorASCII(ctx, s.index)
		if err != nil {
			log.Printf("%s string: %v", s.label, err)
			continue
		}
		fmt.Printf("%s: %s\n", s.label, str)
	}
}
