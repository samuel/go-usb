//go:build usbhw && (linux || freebsd)

package qemutest

import (
	"context"
	"encoding/binary"
	"strings"
	"testing"
	"time"

	"samuelks.com/usb"
)

// uasInterface returns the device's UAS alternate setting, if any. UAS over xHCI
// is what exercises USB 3.0 bulk streams.
func uasInterface(d *usb.Device) (*usb.InterfaceDescriptor, bool) {
	if d == nil || d.Descriptor == nil {
		return nil, false
	}
	for _, cfg := range d.Descriptor.Configurations {
		for _, ci := range cfg.Interfaces {
			for _, alt := range ci.AltSettings {
				if alt.InterfaceClass == classMassStorage && alt.InterfaceSubclass == 0x06 && alt.InterfaceProtocol == 0x62 {
					return alt, true
				}
			}
		}
	}
	return nil, false
}

// TestBulkStreams exercises the stream allocation ioctls and the stream-carrying
// URB submit path against an emulated usb-uas device on a SuperSpeed bus. It skips
// when the device or kernel does not support streams.
func TestBulkStreams(t *testing.T) {
	dev := requireDevice(t, "usb-uas (bulk streams) device", func(d *usb.Device) bool {
		_, ok := uasInterface(d)
		return openable(d) && ok
	})
	alt, _ := uasInterface(dev)

	// Collect only the stream-capable bulk endpoints. A SuperSpeed endpoint
	// companion is present only when the device enumerated at SuperSpeed, and the
	// low 5 bits of its Attributes are the MaxStreams exponent, so a non-zero
	// value means the endpoint advertises stream support.
	//
	// This is the same condition the kernel's usb_alloc_streams() requires, so it
	// both gates the test on real support and excludes bulk endpoints without it,
	// such as the UAS command pipe: the ioctl rejects the whole request with
	// EINVAL if any listed endpoint has a zero-MaxStreams companion.
	var streamEps []int
	inEp := -1
	for _, ep := range alt.Endpoints {
		if ep.Attributes&0x03 != xferBulk {
			continue
		}
		if ep.Companion == nil || ep.Companion.Attributes&0x1f == 0 {
			continue
		}
		streamEps = append(streamEps, int(ep.EndpointAddress))
		if ep.EndpointAddress&0x80 != 0 && inEp < 0 {
			inEp = int(ep.EndpointAddress)
		}
	}
	if len(streamEps) == 0 {
		t.Skip("UAS interface advertises no stream-capable bulk endpoints (device not SuperSpeed or MaxStreams=0)")
	}

	h, err := dev.Open(usb.WithAutoDetachKernelDriver())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })

	ctx := context.Background()
	if err := h.ClaimInterface(ctx, int(alt.InterfaceNumber)); err != nil {
		t.Fatalf("ClaimInterface(%d): %v", alt.InterfaceNumber, err)
	}

	enableStreams(t)
	const wantStreams = 16
	n, err := h.AllocStreams(wantStreams, streamEps)
	if err != nil {
		// The endpoints advertised stream support, so allocation should succeed. A
		// failure points at the request building or a genuine regression rather
		// than an unsupported environment, so fail rather than skip.
		t.Fatalf("AllocStreams(%d, %v): %v", wantStreams, streamEps, err)
	}
	if n == 0 {
		t.Skip("device allocated 0 streams (no SuperSpeed stream support)")
	}
	t.Logf("allocated %d streams across %d endpoints", n, len(streamEps))
	// Free the streams before the handle closes and before any URB outlives them.
	t.Cleanup(func() { _ = h.FreeStreams(streamEps) })

	if inEp < 0 {
		return // allocating and freeing alone already exercised the ioctls
	}
	// Submit a read on a stream with no preceding command, so it will not complete
	// on its own, then cancel it, exercising the stream-carrying URB and the
	// discard and reap path.
	tr, err := h.SubmitBulkStream(inEp, usb.DirectionIn, 1, make([]byte, 64))
	if err != nil {
		t.Fatalf("SubmitBulkStream: %v", err)
	}
	if err := tr.Cancel(); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	select {
	case <-tr.Done():
		if s := tr.Status(); s != usb.TransferCancelled {
			t.Logf("stream URB completed with status %s", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cancelled stream URB")
	}
}

// uasPipes returns the interface's endpoints by UAS pipe ID, from the Pipe Usage
// class descriptor that follows each endpoint descriptor.
func uasPipes(alt *usb.InterfaceDescriptor) map[byte]int {
	pipes := map[byte]int{}
	for _, ep := range alt.Endpoints {
		if x := ep.Extra; len(x) >= 4 && x[1] == 0x24 {
			pipes[x[2]] = int(ep.EndpointAddress)
		}
	}
	return pipes
}

// TestUASInquiry runs a SCSI INQUIRY over UAS, whose status and data phases
// travel on the bulk stream numbered after the command's tag.
func TestUASInquiry(t *testing.T) {
	requireStreamIO(t)
	dev := requireDevice(t, "usb-uas (bulk streams) device", func(d *usb.Device) bool {
		_, ok := uasInterface(d)
		return openable(d) && ok
	})
	alt, _ := uasInterface(dev)
	const (
		commandPipe = 1
		statusPipe  = 2
		dataInPipe  = 3
	)
	pipes := uasPipes(alt)
	if len(pipes) < 3 {
		t.Fatalf("UAS pipes = %v", pipes)
	}
	h, err := dev.Open(usb.WithAutoDetachKernelDriver())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.ClaimInterface(ctx, int(alt.InterfaceNumber)); err != nil {
		t.Fatalf("ClaimInterface: %v", err)
	}
	enableStreams(t)
	if err := h.SetInterfaceAltSetting(ctx, int(alt.InterfaceNumber), int(alt.AlternateSetting)); err != nil {
		t.Fatalf("SetInterfaceAltSetting: %v", err)
	}
	streamEps := []int{pipes[statusPipe], pipes[dataInPipe]}
	if _, err := h.AllocStreams(4, streamEps); err != nil {
		t.Fatalf("AllocStreams: %v", err)
	}
	t.Cleanup(func() { _ = h.FreeStreams(streamEps) })

	for tag := uint16(1); tag <= 3; tag++ {
		status, data := make([]byte, 128), make([]byte, 36)
		statusTr, err := h.SubmitBulkStream(pipes[statusPipe], usb.DirectionIn, uint32(tag), status)
		if err != nil {
			t.Fatalf("submit status: %v", err)
		}
		dataTr, err := h.SubmitBulkStream(pipes[dataInPipe], usb.DirectionIn, uint32(tag), data)
		if err != nil {
			t.Fatalf("submit data: %v", err)
		}
		cmd := make([]byte, 32)
		cmd[0] = 0x01 // COMMAND IU
		binary.BigEndian.PutUint16(cmd[2:], tag)
		copy(cmd[16:], []byte{0x12, 0, 0, 0, byte(len(data)), 0}) // INQUIRY
		if _, err := h.BulkTransfer(ctx, pipes[commandPipe], usb.DirectionOut, cmd); err != nil {
			t.Fatalf("send command: %v", err)
		}
		if n, err := dataTr.Wait(ctx); err != nil || n != len(data) {
			t.Fatalf("tag %d data = (%d, %v)", tag, n, err)
		}
		n, err := statusTr.Wait(ctx)
		if err != nil || n < 8 {
			t.Fatalf("tag %d status = (%d, %v)", tag, n, err)
		}
		if status[0] != 0x03 || binary.BigEndian.Uint16(status[2:]) != tag || status[6] != 0 {
			t.Errorf("tag %d SENSE IU = % x, want GOOD", tag, status[:n])
		}
		if vendor := strings.TrimSpace(string(data[8:16])); vendor != "QEMU" {
			t.Errorf("tag %d INQUIRY vendor = %q", tag, vendor)
		}
	}
}
