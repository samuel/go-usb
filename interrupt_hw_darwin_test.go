//go:build darwin && usbhw

package usb

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"
	"time"
)

// CTAPHID constants (FIDO Client to Authenticator Protocol, HID transport).
const (
	ctapBroadcastCID = 0xffffffff
	ctapInit         = 0x86
	ctapPacketSize   = 64
)

// TestInterruptFIDO captures the FIDO security key USB_FIDO_DEVICE names
// (vvvv:pppp) and runs CTAPHID_INIT handshakes over its interrupt endpoints,
// one with the async API and one with the sync API. INIT only allocates a
// channel; it touches no credentials.
func TestInterruptFIDO(t *testing.T) {
	d := captureDevice(t, "USB_FIDO_DEVICE")
	ctx := context.Background()
	iface, in, out := -1, 0, 0
	for _, i := range d.Interfaces {
		var ein, eout int
		for _, ep := range i.Endpoints {
			if ep.Attributes&0x03 == 0x03 && ep.MaxPacketSize == ctapPacketSize {
				if ep.Address&0x80 != 0 {
					ein = int(ep.Address)
				} else {
					eout = int(ep.Address)
				}
			}
		}
		if i.Class == 0x03 && ein != 0 && eout != 0 {
			iface, in, out = i.Number, ein, eout
			break
		}
	}
	if iface < 0 {
		t.Fatalf("%04x:%04x has no HID interface with 64-byte interrupt IN and OUT endpoints", d.VendorID, d.ProductID)
	}
	h, err := d.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close() //nolint:errcheck // test cleanup
	if err := h.DetachKernelDriverAndClaimInterface(ctx, iface); err != nil {
		t.Fatal(err)
	}
	t.Logf("interface %d, OUT %#x IN %#x", iface, out, in)

	initPacket := func(nonce uint64) []byte {
		p := make([]byte, ctapPacketSize)
		binary.BigEndian.PutUint32(p, ctapBroadcastCID)
		p[4] = ctapInit
		binary.BigEndian.PutUint16(p[5:], 8)
		binary.BigEndian.PutUint64(p[7:], nonce)
		return p
	}
	checkReply := func(resp []byte, n int, nonce []byte) {
		t.Helper()
		if n < 7+17 || binary.BigEndian.Uint32(resp) != ctapBroadcastCID || resp[4] != ctapInit {
			t.Fatalf("reply %x", resp[:n])
		}
		if !bytes.Equal(resp[7:15], nonce) {
			t.Errorf("nonce %x, sent %x", resp[7:15], nonce)
		}
		t.Logf("channel %#08x, CTAPHID version %d, device version %d.%d.%d",
			binary.BigEndian.Uint32(resp[15:]), resp[19], resp[20], resp[21], resp[22])
	}

	wctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	// Async.
	req := initPacket(0x0102030405060708)
	tin, err := h.SubmitInterrupt(in, DirectionIn, make([]byte, ctapPacketSize))
	if err != nil {
		t.Fatal(err)
	}
	tout, err := h.SubmitInterrupt(out, DirectionOut, req)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := tout.Wait(wctx); n != ctapPacketSize || err != nil {
		t.Fatalf("OUT: n=%d err=%v", n, err)
	}
	n, err := tin.Wait(wctx)
	if err != nil {
		t.Fatalf("IN: %v", err)
	}
	resp := make([]byte, ctapPacketSize)
	copy(resp, tin.buf)
	checkReply(resp, n, req[7:15])

	// Sync.
	req = initPacket(0x1112131415161718)
	if n, err := h.InterruptTransfer(wctx, out, DirectionOut, req); n != ctapPacketSize || err != nil {
		t.Fatalf("sync OUT: n=%d err=%v", n, err)
	}
	n, err = h.InterruptTransfer(wctx, in, DirectionIn, resp)
	if err != nil {
		t.Fatalf("sync IN: %v", err)
	}
	checkReply(resp, n, req[7:15])
}
