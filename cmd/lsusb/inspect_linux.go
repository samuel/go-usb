package main

import (
	"context"
	"fmt"
	"log"

	"samuelks.com/usb"
)

// inspect opens the device matching vid and pid and prints read-only details,
// performing no data transfers.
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

	if caps, err := h.Capabilities(ctx); err != nil {
		log.Printf("capabilities: %v", err)
	} else {
		fmt.Printf("Capabilities: %#x\n", caps)
	}
	if speed, err := h.Speed(ctx); err != nil {
		log.Printf("speed: %v", err)
	} else {
		fmt.Printf("Speed: %d\n", speed)
	}
	if cfg, err := h.ActiveConfiguration(ctx); err != nil {
		log.Printf("active config: %v", err)
	} else {
		fmt.Printf("Active configuration: %d\n", cfg)
	}
	if drv, err := h.KernelDriver(ctx, 0); err != nil {
		log.Printf("driver: %v", err)
	} else {
		fmt.Printf("Interface 0 kernel driver: %q\n", drv)
	}
	if bos, err := h.BOSDescriptor(ctx); err != nil {
		log.Printf("BOS: %v", err)
	} else {
		printBOS(bos)
	}
}

// printBOS prints the device's BOS capability descriptors, decoding the common
// types and printing raw bytes for the rest.
func printBOS(bos *usb.BOSDescriptor) {
	if len(bos.DeviceCapabilities) == 0 {
		return
	}
	fmt.Println("BOS device capabilities:")
	for _, c := range bos.DeviceCapabilities {
		switch {
		case c.USB2Ext != nil:
			fmt.Printf("  USB 2.0 Extension: LPM=%t bmAttributes=%#x\n", c.USB2Ext.LPMSupported, c.USB2Ext.Attributes)
		case c.SuperSpeed != nil:
			fmt.Printf("  SuperSpeed: speeds=%#x U1exit=%dus U2exit=%dus\n", c.SuperSpeed.SpeedsSupported, c.SuperSpeed.U1ExitLatency, c.SuperSpeed.U2ExitLatency)
		case c.ContainerID != nil:
			fmt.Printf("  Container ID: %x\n", c.ContainerID.ContainerID)
		case c.SuperSpeedPlus != nil:
			fmt.Printf("  SuperSpeedPlus: %d sublink attribute(s)\n", len(c.SuperSpeedPlus.SublinkAttributes))
			for i, a := range c.SuperSpeedPlus.SublinkAttributes {
				fmt.Printf("    [%d] SSID=%d LSE=%d ST=%d LP=%d mantissa=%d\n", i, a.SSID, a.LaneSpeedExponent, a.SublinkType, a.LinkProtocol, a.LaneSpeedMantissa)
			}
		default:
			fmt.Printf("  Type=%#x raw=%x\n", c.Type, c.Data)
		}
	}
}
