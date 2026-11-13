#!/usr/bin/env bash
#
# run-qemu-tests.sh — run the full usbhw integration suite under QEMU.
#
# These tests drive the real Linux kernel USB stack (sysfs enumeration,
# /dev/bus/usb ioctls, the URB submit/reap/epoll engine, and netlink uevents)
# against QEMU-emulated USB devices. Each scenario runs
# `qemu-test test`, which wraps `go test -exec qemu-test`: go test cross-compiles
# the internal/qemutest package for linux (with the `usbhw` build tag) and qemu-test boots
# a Linux VM with the requested devices, runs the binary there as root, and
# passes its exit status back. No host Linux and no physical hardware are needed
# (this runs from macOS too). See the README "Testing with qemu-test" section.
#
# Each test self-selects by walking the enumerated bus and t.Skip()s when its
# device is absent, so the suite is split into scenarios — one VM boot per device
# class, scoped with -run so only the relevant tests run in each. The hotplug
# scenario deliberately attaches *only* the controller (the test QMP-adds/removes
# its own keyboard).
#
# Usage:
#   ./run-qemu-tests.sh [qemu-test VM flags...] [-- go test flags...]
#
# Arguments before "--" are qemu-test VM flags; arguments after it are go test
# flags. Both are forwarded to every scenario, e.g.:
#   ./run-qemu-tests.sh -v                  # verbose qemu-test (boot console) output
#   ./run-qemu-tests.sh -kvm on             # require KVM acceleration
#   ./run-qemu-tests.sh -arch ppc64         # big-endian guest
#   ./run-qemu-tests.sh -- -timeout 15m     # go test timeout (the VM limit is this plus 1m)
#
# Select a subset of scenarios with the SCENARIOS env var (space-separated):
#   SCENARIOS="hid hotplug" ./run-qemu-tests.sh
# Valid scenarios: hid storage audio uas hotplug
#
# Exit status is non-zero if any scenario fails.

set -euo pipefail

case "${1:-}" in
-h | --help)
	sed -n '2,/^set -euo/p' "$0" | sed 's/^# \{0,1\}//; s/^#$//; $d'
	exit 0
	;;
esac

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
cd "$SCRIPT_DIR"

readonly PKG=./internal/qemutest
readonly TAGS=usbhw

# Locate qemu-test: prefer $PATH, fall back to $(go env GOPATH)/bin.
if ! command -v qemu-test >/dev/null 2>&1; then
	gobin="$(go env GOPATH)/bin"
	if [ -x "$gobin/qemu-test" ]; then
		export PATH="$gobin:$PATH"
	else
		echo "error: qemu-test not found in PATH or $gobin" >&2
		echo "       install it with: go install samuelks.com/qemu-test@latest" >&2
		exit 1
	fi
fi

# Split the arguments at "--": VM flags before, go test flags after.
VM_EXTRA=()
GO_EXTRA=()
seen_sep=0
for a in "$@"; do
	if [ "$seen_sep" -eq 0 ] && [ "$a" = "--" ]; then
		seen_sep=1
	elif [ "$seen_sep" -eq 0 ]; then
		VM_EXTRA+=("$a")
	else
		GO_EXTRA+=("$a")
	fi
done

# A small zeroed raw image backs the usb-storage and usb-uas SCSI disks. The
# bulk/stream tests only issue a SCSI INQUIRY (no data read), so any backing
# works; scenarios run sequentially, so one shared image is fine.
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
readonly DISK="$WORK/disk.img"
dd if=/dev/zero of="$DISK" bs=1048576 count=16 2>/dev/null

declare -i FAILED=0
declare -a RESULTS=()

# run NAME TEST-REGEX [qemu-test device/arg flags...]
run() {
	local name="$1" run_re="$2"
	shift 2
	# ${X[@]+...} guards the empty-array expansion on bash 3.2 (macOS) under set -u.
	local -a cmd=(qemu-test test -module xhci_pci -module usbhid "$@" ${VM_EXTRA[@]+"${VM_EXTRA[@]}"}
		-- -tags "$TAGS" -v -run "$run_re" ${GO_EXTRA[@]+"${GO_EXTRA[@]}"} "$PKG")
	echo
	echo "==> [$name] starting"
	printf '    '
	printf '%q ' "${cmd[@]}"
	echo
	if "${cmd[@]}"; then
		RESULTS+=("PASS  $name")
		echo "<== [$name] PASS"
	else
		RESULTS+=("FAIL  $name")
		FAILED+=1
		echo "<== [$name] FAIL"
	fi
}

SCENARIOS="${SCENARIOS:-hid storage audio uas hotplug}"

for s in $SCENARIOS; do
	case "$s" in
	hid)
		# Foundation (enumerate/open/control/strings — any device) plus the HID
		# tests: kernel-driver detach/attach, async interrupt-IN, async cancel,
		# sync interrupt-IN deadline and Close.
		run hid \
			'^(TestEnumerateTopology|TestOpenAndQuery|TestControlGetDescriptor|TestStringDescriptors|TestDetachAttachKernelDriver|TestInterruptTransfer|TestAsyncCancel|TestSyncInterruptDeadlineAndClose)$' \
			-qemu.device qemu-xhci,id=xhci \
			-qemu.device usb-kbd,bus=xhci.0
		;;
	storage)
		# Bulk IN+OUT round trip (SCSI INQUIRY over Bulk-Only Transport, sync and
		# async) plus ClearHalt/ResetEndpoint, against an emulated mass-storage disk.
		run storage \
			'^(TestBulkRoundTrip|TestClearHaltAndReset)$' \
			-qemu.device qemu-xhci,id=xhci \
			-qemu.arg "-drive if=none,id=usbdisk,file=$DISK,format=raw" \
			-qemu.device usb-storage,bus=xhci.0,drive=usbdisk
		;;
	audio)
		# Isochronous transfer end to end against usb-audio (needs an audiodev backing).
		run audio \
			'^TestIsochronous$' \
			-qemu.device qemu-xhci,id=xhci \
			-qemu.arg "-audiodev none,id=snd0" \
			-qemu.device usb-audio,bus=xhci.0,audiodev=snd0
		;;
	uas)
		# Bulk streams (ALLOC_STREAMS / SubmitBulkStream / FREE_STREAMS) against
		# usb-uas on SuperSpeed xHCI. QEMU's UAS advertises streams on its status
		# and data pipes (but not the command pipe), so the test allocates streams
		# on the stream-capable endpoints and exercises the stream-id submit path.
		run uas \
			'^TestBulkStreams$' \
			-qemu.device qemu-xhci,id=xhci \
			-qemu.arg "-drive if=none,id=uasdisk,file=$DISK,format=raw" \
			-qemu.device usb-uas,id=uas,bus=xhci.0 \
			-qemu.device scsi-hd,bus=uas.0,drive=uasdisk
		;;
	hotplug)
		# Hotplug arrive/leave over the QMP control channel. The test QMP-adds and
		# QMP-removes its own keyboard, so attach only the controller (no kbd).
		run hotplug \
			'^TestHotplugArriveAndLeave$' \
			-qemu.device qemu-xhci,id=xhci
		;;
	*)
		echo "error: unknown scenario '$s' (valid: hid storage audio uas hotplug)" >&2
		exit 2
		;;
	esac
done

echo
echo "==> summary"
for r in "${RESULTS[@]}"; do
	echo "    $r"
done

if ((FAILED > 0)); then
	echo "==> $FAILED scenario(s) failed"
	exit 1
fi
echo "==> all scenarios passed"