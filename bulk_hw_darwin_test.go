//go:build darwin && usbhw

package usb

import (
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
	"time"
)

// PTP (still image class) container types and codes.
const (
	ptpCommand       = 1
	ptpData          = 2
	ptpResponse      = 3
	ptpGetDeviceInfo = 0x1001
	ptpOK            = 0x2001
)

// openPTP opens a device with an unowned PTP interface (class 06/01/01), such
// as an iPhone, claims it, and returns its bulk OUT and IN endpoints.
func openPTP(t *testing.T) (*DeviceHandle, int, int) {
	t.Helper()
	ctx := context.Background()
	roots, err := NewContext().EnumerateDevices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range allDevices(roots) {
		for _, in := range d.Interfaces {
			if in.Class != 0x06 || in.SubClass != 1 || in.Protocol != 1 || in.Driver != "" {
				continue
			}
			var out, inEP int
			for _, ep := range in.Endpoints {
				if ep.Attributes&0x03 == 0x02 {
					if ep.Address&0x80 != 0 {
						inEP = int(ep.Address)
					} else {
						out = int(ep.Address)
					}
				}
			}
			if out == 0 || inEP == 0 {
				continue
			}
			h, err := d.Open()
			if err != nil {
				t.Fatal(err)
			}
			if err := h.ClaimInterface(ctx, in.Number); err != nil {
				h.Close() //nolint:errcheck // test cleanup
				t.Fatalf("claim PTP interface of %04x:%04x: %v", d.VendorID, d.ProductID, err)
			}
			t.Cleanup(func() { h.Close() }) //nolint:errcheck // test cleanup
			t.Logf("PTP on %04x:%04x interface %d, OUT %#x IN %#x", d.VendorID, d.ProductID, in.Number, out, inEP)
			return h, out, inEP
		}
	}
	t.Skip("no device with an unowned PTP interface (connect an iPhone or a camera)")
	return nil, 0, 0
}

// ptpContainer parses a PTP container header.
func ptpContainer(b []byte) (length uint32, typ, code uint16) {
	if len(b) < 12 {
		return 0, 0, 0
	}
	return binary.LittleEndian.Uint32(b), binary.LittleEndian.Uint16(b[4:]), binary.LittleEndian.Uint16(b[6:])
}

// TestAsyncBulkPTP runs a PTP GetDeviceInfo transaction over the public async
// bulk API: a command OUT, a data phase IN read with WithShortNotOK, which
// the short reply turns into ErrShortTransfer, and a response IN.
func TestAsyncBulkPTP(t *testing.T) {
	h, out, in := openPTP(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cmd := make([]byte, 12)
	binary.LittleEndian.PutUint32(cmd, 12)
	binary.LittleEndian.PutUint16(cmd[4:], ptpCommand)
	binary.LittleEndian.PutUint16(cmd[6:], ptpGetDeviceInfo)
	tr, err := h.SubmitBulk(out, DirectionOut, cmd)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := tr.Wait(ctx); n != 12 || err != nil {
		t.Fatalf("command: n=%d err=%v", n, err)
	}

	data := make([]byte, 64<<10)
	tr, err = h.SubmitBulk(in, DirectionIn, data, WithShortNotOK())
	if err != nil {
		t.Fatal(err)
	}
	n, err := tr.Wait(ctx)
	if !errors.Is(err, ErrShortTransfer) || tr.Status() != TransferShort {
		t.Errorf("data phase: err=%v status=%v, want ErrShortTransfer", err, tr.Status())
	}
	length, typ, code := ptpContainer(data[:n])
	if typ != ptpData || code != ptpGetDeviceInfo || int(length) != n {
		t.Errorf("data container: length %d type %d code %#x, read %d bytes", length, typ, code, n)
	}
	t.Logf("DeviceInfo: %d bytes", n)

	resp := make([]byte, 512)
	tr, err = h.SubmitBulk(in, DirectionIn, resp)
	if err != nil {
		t.Fatal(err)
	}
	n, err = tr.Wait(ctx)
	if err != nil {
		t.Fatalf("response: %v", err)
	}
	if _, typ, code := ptpContainer(resp[:n]); typ != ptpResponse || code != ptpOK {
		t.Errorf("response: type %d code %#x, want OK", typ, code)
	}

	// A high-speed bulk endpoint has no streams; asking runs the IOKit stream
	// query on real hardware.
	if _, err := h.AllocStreams(2, []int{in}); err == nil || !strings.Contains(err.Error(), "does not support bulk streams") {
		t.Errorf("AllocStreams on a high-speed endpoint = %v", err)
	}
}

// TestAsyncBulkCancelIdle cancels an IN transfer on an idle bulk endpoint and
// runs a sync read into its deadline, on a real device.
func TestAsyncBulkCancelIdle(t *testing.T) {
	h, _, in := openPTP(t)
	tr, err := h.SubmitBulk(in, DirectionIn, make([]byte, 512))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if tr.Status() != TransferPending {
		t.Fatalf("idle IN completed: %v", tr.Status())
	}
	if err := tr.Cancel(); err != nil {
		t.Fatal(err)
	}
	<-tr.Done()
	if _, err := tr.Result(); tr.Status() != TransferCancelled || !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled transfer: status %v err %v", tr.Status(), err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := h.BulkTransfer(ctx, in, DirectionIn, make([]byte, 512)); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("sync read on an idle endpoint = %v, want DeadlineExceeded", err)
	}
}
