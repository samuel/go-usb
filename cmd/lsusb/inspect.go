//go:build linux || darwin

package main

import (
	"context"
	"io"
	"log"
	"os"

	"samuelks.com/usb"
)

// inspect opens the device matching vid and pid and prints read-only details:
// handle queries, string descriptors, the descriptor tree, and the BOS. It
// performs no data transfers.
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
	if err := printDetails(ctx, os.Stdout, h); err != nil {
		log.Fatal(err)
	}
}

// printDetails prints what an open handle reports about its device. A query
// that fails is logged and skipped; only a write error is returned.
func printDetails(ctx context.Context, out io.Writer, h *usb.DeviceHandle) error {
	w := &errWriter{w: out}
	d := h.Device()
	w.printf("Device %04x:%04x, bus %d, address %d\n", d.VendorID, d.ProductID, d.BusNum, d.DevNum)
	if speed, err := h.Speed(ctx); err != nil {
		log.Printf("speed: %v", err)
	} else {
		w.printf("Speed: %v\n", speed)
	}
	if caps, err := h.Capabilities(ctx); err != nil {
		log.Printf("capabilities: %v", err)
	} else {
		w.printf("Capabilities: %#x\n", caps)
	}
	if cfg, err := h.ActiveConfiguration(ctx); err != nil {
		log.Printf("active configuration: %v", err)
	} else {
		w.printf("Active configuration: %d\n", cfg)
	}
	for _, s := range []struct {
		label string
		read  func(context.Context) (string, error)
	}{
		{"Manufacturer", h.ManufacturerString},
		{"Product", h.ProductString},
		{"Serial", h.SerialNumberString},
	} {
		if str, err := s.read(ctx); err != nil {
			log.Printf("%s string: %v", s.label, err)
		} else if str != "" {
			w.printf("%s: %s\n", s.label, str)
		}
	}
	for _, in := range d.Interfaces {
		if drv, err := h.KernelDriver(ctx, in.Number); err != nil {
			log.Printf("interface %d driver: %v", in.Number, err)
		} else {
			w.printf("Interface %d driver: %s\n", in.Number, orNone(drv))
		}
	}
	if d.Descriptor == nil {
		return w.err
	}
	printDescriptor(w, d.Descriptor)
	// Only devices of USB 2.01 and later have a BOS; older ones stall the
	// request.
	if dd := d.Descriptor.Device; dd != nil && dd.BCDUSB >= 0x0201 {
		if bos, err := h.BOSDescriptor(ctx); err != nil {
			log.Printf("BOS: %v", err)
		} else {
			printBOS(w, bos)
		}
	}
	return w.err
}
