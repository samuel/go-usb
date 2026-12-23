//go:build usbhw

package qemutest

import (
	"bufio"
	"compress/gzip"
	"os"
	"strings"
	"testing"
)

// settleBus does nothing: the guest's USB bus is enumerated by the time the
// tests start.
func settleBus(*testing.T) {}

// requireStreamIO does nothing: stream transfers run on QEMU's xHCI.
func requireStreamIO(*testing.T) {}

// enableStreams does nothing: Linux always supports bulk streams.
func enableStreams(*testing.T) {}

// logKernelConfig dumps the kernel's USB config, where /proc/config.gz exposes
// it, so a missing class driver is easy to diagnose.
func logKernelConfig(t *testing.T) {
	t.Helper()
	f, err := os.Open("/proc/config.gz")
	if err != nil {
		t.Logf("kernel config unavailable: %v", err)
		return
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Logf("kernel config gunzip: %v", err)
		return
	}
	defer func() { _ = gz.Close() }()
	sc := bufio.NewScanner(gz)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "CONFIG_USB") || strings.Contains(line, "XHCI") || strings.Contains(line, "SND_USB") || strings.Contains(line, "UAS") {
			t.Logf("kernel: %s", line)
		}
	}
}
