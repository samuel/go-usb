# go-usb

A pure-Go USB library — **no cgo, no libusb dependency**. It provides the
capability set of [libusb](https://libusb.info/): device enumeration,
descriptors, synchronous and asynchronous transfers, and device management. On
**Linux** it is built directly on sysfs and the usbfs ioctl interface. **macOS**
support is being added in phases: it currently provides device enumeration;
device open with **synchronous transfers** (control, bulk, interrupt), interface
claim, configuration/alt-setting selection, reset, clear-halt, and string/BOS
descriptor reads; **asynchronous bulk/interrupt transfers**; **isochronous
transfers and USB 3.0 bulk streams**; and **hotplug** (`HotplugEvents`) — all via
IOKit, called at runtime through [purego](https://github.com/ebitengine/purego) so
the build stays cgo-free. (The macOS iso and bulk-stream paths are code-complete
but not yet validated on hardware — see Requirements.)

This is a work in progress. See [`todo.md`](todo.md) for the roadmap. Working
today: sysfs enumeration with full hierarchical descriptor parsing, device
open/claim, synchronous and asynchronous control/bulk/interrupt transfers,
isochronous transfers, bulk streams, hotplug via netlink uevents, device
management (reset, configuration, kernel-driver attach/detach, hub-port and
drop-privileges ioctls), lsusb-style enumeration/naming (endpoints, associated
device nodes, power/wakeup, qualified `usb.ids` class names, with a udev hwdb name
fallback when `usb.ids` is absent), buffer pooling / zero-copy DMA buffers, and typed errors shared by both
platforms.

## Feature parity with libusb

| libusb capability | go-usb |
| --- | --- |
| Context init / teardown | `NewContext`, `Context.Close` |
| Enumerate devices | `Context.EnumerateDevices` (sysfs) |
| Open device | `Context.OpenDeviceWithVIDPID`, `(*Device).Open` |
| Device/config/interface/endpoint descriptors | parsed `Device.Descriptor` tree; `ConfigDescriptor`, `ActiveConfigDescriptor` |
| String descriptors | `StringDescriptor(ASCII)`, `Manufacturer/Product/SerialNumberString` |
| BOS descriptor | `BOSDescriptor` (USB 2.0 Extension / SuperSpeed / Container ID / SuperSpeedPlus decoded into typed fields; unknown types kept raw) |
| Claim / release interface | `ClaimInterface`, `ReleaseInterface` |
| Get / set configuration | `ActiveConfiguration`, `SetConfiguration` |
| Set interface alt setting | `SetInterfaceAltSetting` |
| Detach / attach kernel driver | `DetachKernelDriver`, `AttachKernelDriver`, `WithAutoDetachKernelDriver` |
| Control transfer | `ControlTransfer` |
| Bulk / interrupt transfer | `BulkTransfer`, `InterruptTransfer` |
| Asynchronous transfers | `SubmitBulk`, `SubmitInterrupt` → `Transfer` (`Wait`/`Done`/`Cancel`) |
| Isochronous transfers | `SubmitIso` → `IsoTransfer` |
| Bulk streams (USB 3.0) | `AllocStreams`, `SubmitBulkStream`, `FreeStreams` |
| Event handling | automatic per-handle poller (no manual `handle_events` loop) |
| Clear halt / reset endpoint / reset device | `ClearHalt`, `ResetEndpoint`, `Reset` |
| Hub port claim/release, connect/port info | `ClaimPort`, `ReleasePort`, `ConnectInfo`, `HubPortInfo` |
| Drop privileges | `DropPrivileges` |
| Speed / capabilities | `Speed`, `Capabilities` |
| Hotplug notification | `Context.HotplugEvents` (netlink; no libudev) |
| Zero-copy DMA buffers (`libusb_dev_mem_alloc`) | `AllocDMABuffer`, `FreeDMABuffer` |
| Bus / port / parent topology | `Device.BusNum`/`DevNum`/`Port`/`Children`, `cmd/lsusb -t` |
| Vendor/product/class names | `usbids` package: `LoadIDs` (`usb.ids`) + `LoadHWDB` (udev hwdb fallback), `(*IDs).ClassName`; `(*Device).Name(sources...)` |
| macOS backend | ◑ enumeration, open, sync + async bulk/interrupt, iso & bulk streams, hotplug (IOKit via purego; bulk streams unverified on hw). Same `DeviceHandle` API as Linux; kernel-driver detach captures the whole device (root); `ClaimPort`/`ReleasePort`, `DropPrivileges`, and DMA-buffer methods return `ErrUnsupported` |
| Windows backend | ✗ (the OS backend is isolated; see `doc.go`) |
| `/dev/bus/usb` enumeration fallback | ✗ sysfs only |
| Typed error codes | ✓ `ErrNoDevice`, `ErrTimeout`, `ErrBusy`, `ErrAccess`, `ErrTransferStall`, … (Linux errno still matches) |

## Requirements

- Go 1.24+ (uses `os.OpenRoot`).
- The build is cgo-free on every supported OS (`CGO_ENABLED=0` works). The
  OS-specific backends are isolated behind a build-tag/filename boundary, so
  building for an unsupported OS fails cleanly with "build constraints exclude all
  Go files" rather than cryptic errors.
- **Linux** (full support): a host with sysfs mounted at `/sys`. The kernel I/O
  backend (`internal/usbfs`) is guarded by `//go:build linux` and is portable
  across Linux architectures (32/64-bit, little- and big-endian) — descriptor
  decoding is little-endian regardless of host byte order, and the usbfs ioctl
  request numbers are computed per GOARCH (struct sizes vary by word size, and the
  PowerPC/MIPS/SPARC family uses a different ioctl encoding than x86/arm) and
  machine-verified against golden values from the kernel headers.
  Opening a device for I/O requires access to its `/dev/bus/usb/BBB/DDD` node —
  run as root, or install a udev rule granting your user read/write on the device.
- **macOS** (enumeration + open + synchronous transfers): IOKit is called at
  runtime via [purego](https://github.com/ebitengine/purego). Enumeration needs no
  special permissions. Device I/O uses IOUSBLib's CFPlugIn interfaces; opening a
  device for control transfers usually works, but **claiming an interface** (for
  bulk/interrupt) requires that interface not be owned exclusively by a macOS
  kernel driver, otherwise it fails with `usb.ErrAccess` (`KernelDriver` reports
  the owner). A device another client already holds open, such as a hub, opens
  shared, as with libusb: control transfers and queries work, but
  `SetConfiguration` and `Reset` fail with `usb.ErrAccess`. Transfers,
  synchronous and asynchronous, complete on a dedicated CFRunLoop thread and
  honor `ctx` cancellation and deadlines; IOUSBLib calls are serialized, but no
  transfer holds the handle while it waits, so IN and OUT run concurrently. **Isochronous
  transfers** (`SubmitIso`, via `IOUSBInterfaceInterface650`, macOS 10.9+) are
  verified on a webcam microphone captured with `DetachKernelDriver`. **Bulk
  streams** (`AllocStreams`/`SubmitBulkStream`) are implemented but unverified:
  they need a UAS device, and macOS never captures mass-storage interfaces, so
  no UAS interface can be claimed. **Hotplug** (`HotplugEvents`) works via IOKit matching
  notifications (future-only, like Linux). The handle has every Linux method, so
  code compiles on both: `Speed`, `ConnectInfo`, `KernelDriver`, `HubPortInfo`
  (from the registry's port entries), and `Capabilities` (only
  `CapNoPacketSizeLim`) work, and `ClaimPort`/`ReleasePort`, `DropPrivileges`,
  and the DMA-buffer methods, which have no IOKit equivalent, return an error
  wrapping `usb.ErrUnsupported`. **Kernel drivers** are detached per device, not per
  interface: `DetachKernelDriver` (and `WithAutoDetachKernelDriver`) *captures*
  the device, terminating the drivers of the device and all its interfaces
  except mass-storage ones, and `AttachKernelDriver`, `Close`, or the process
  exiting returns it, after which the device re-enumerates. Capturing needs root
  or the `com.apple.vm.device-access` entitlement; without either it fails with
  `usb.ErrAccess` (IOKit itself would report success and do nothing). The
  entitlement path is untested. `Close`, `ReleaseInterface`,
  and `Reset` abort and complete the affected in-flight async transfers before
  returning, and `SetConfiguration` refuses while any interface is claimed (as
  on Linux).

## Install

```bash
go get samuelks.com/usb
```

## Usage

### Enumerate devices

```go
ctx := context.Background()
usbCtx := usb.NewContext()
defer usbCtx.Close()

devices, err := usbCtx.EnumerateDevices(ctx)
if err != nil {
    log.Fatal(err)
}
ids, _ := usbids.LoadIDs()   // optional usb.ids name database; nil is fine
hwdb, _ := usbids.LoadHWDB() // optional udev hwdb fallback; nil is fine
for _, d := range devices {
    fmt.Printf("%03d/%03d %04x:%04x %s\n", d.BusNum, d.DevNum, d.VendorID, d.ProductID, d.Name(ids, hwdb))
}
```

Each enumerated `*Device` carries its sysfs metadata — parsed `Descriptor` tree,
power/`Wakeup`, `MaxPowerMilliAmps`, and per-`Interface` `Endpoints`, bound
`Driver`, and associated `DevNodes` (e.g. `ttyUSB0`, `sound/card1`, storage block
devices). macOS fills the same fields from the IOKit registry, except `Wakeup`:
the descriptor tree comes from the registry's device-descriptor properties plus
the configuration descriptors IOKit caches (no I/O to the device), `Driver` is
the client holding the interface open (a driver, or `pid N, name` for a user
process), and `DevNodes` are BSD names (`disk4`, `en8`) and serial devices
(`cu.usbmodem1101`). `Name` resolves a "vendor product" display name the way usbutils
does: the vendor and the product are each taken from the first `NameSource`
that knows them (both `*usbids.IDs` and `*usbids.HWDB` implement it), each
falling back to the device's own manufacturer or product string. `cmd/lsusb -v`
renders the full tree.

On Linux, enumeration is best-effort per device: a device or interface that
cannot be read (for example one unplugged mid-walk) is logged with `slog` and
skipped along with its subtree, and the rest of the tree is still returned. A
device whose descriptors are malformed is kept with a nil `Descriptor`, so the
devices behind a hub are not lost.

### Open a device and perform a transfer

```go
// Open the first device matching this vendor/product ID.
h, err := usbCtx.OpenDeviceWithVIDPID(ctx, 0x1234, 0x5678)
if err != nil {
    log.Fatal(err) // e.g. usb.ErrDeviceNotFound
}
defer h.Close() // releases claimed interfaces and reattaches kernel drivers

// Claim interface 0, detaching any bound kernel driver first.
if err := h.ClaimInterface(ctx, 0); err != nil {
    log.Fatal(err)
}

// Bulk-read from endpoint 1 IN. Transfers end when the context is cancelled or
// its deadline passes, returning ctx.Err(), and when the handle is closed; with
// neither they block until the transfer completes.
tctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
defer cancel()
buf := make([]byte, 64)
n, err := h.BulkTransfer(tctx, 1, usb.DirectionIn, buf)
if err != nil {
    log.Fatal(err)
}
fmt.Printf("read %d bytes: %x\n", n, buf[:n])
```

Interrupt transfers use the same signature (`h.InterruptTransfer`). The endpoint
may be given as its number (`1`) or its full address (`0x81`); a full address
whose direction bit disagrees with the direction argument is an error. Control
transfers carry at most 65535 data bytes (`wLength`), and asynchronous transfers
at most `math.MaxInt32`. After a stall, recover an endpoint with
`h.ClearHalt(ctx, endpoint)`, which clears the halt on both the host and the
device, or `h.ResetEndpoint(ctx, endpoint)`.

### Errors

Failures match the same sentinels with `errors.Is` on every platform:

| Error | Meaning |
|---|---|
| `ErrNoDevice` | the device was disconnected |
| `ErrTimeout` | the kernel or device timed out |
| `ErrBusy` | the resource is in use, e.g. an interface claimed elsewhere |
| `ErrAccess` | permission denied, or (macOS) the device or interface is held exclusively |
| `ErrTransferStall` | the endpoint stalled |
| `ErrTransferOverflow` | the device sent more than the buffer holds |
| `ErrHandleClosed` | the handle was closed, including transfers that `Close` ended |
| `context.Canceled` / `DeadlineExceeded` | the transfer's `ctx` ended it |

On Linux the kernel's errno is wrapped too, so `errors.Is(err, unix.EPIPE)` still
works. `Close` after an unplug returns nil. `Transfer.Status` is
`TransferPending` until the transfer completes.

### Asynchronous transfers

`SubmitBulk`/`SubmitInterrupt` return immediately with a `*Transfer` you can
await, select on, or cancel. A background event loop (one per open handle) reaps
completions — there is no event loop to pump yourself.

```go
buf := make([]byte, 512)
t, err := h.SubmitBulk(0x81, usb.DirectionIn, buf)
if err != nil {
    log.Fatal(err)
}

// Block until done; cancelling ctx aborts the in-flight transfer.
n, err := t.Wait(ctx)

// ...or fire-and-forget and poll later:
select {
case <-t.Done():
    n, err := t.Result()
    _ = n; _ = err
default:
}

t.Cancel() // request cancellation; completion still arrives via Done()
```

By default a short IN transfer succeeds with fewer bytes. Pass
`usb.WithShortNotOK()` to `SubmitBulk`/`SubmitInterrupt` to have it complete with
`TransferShort` and `ErrShortTransfer` instead (on Linux the kernel's
`USBDEVFS_URB_SHORT_NOT_OK`; on macOS it is checked on completion). `Result`
still reports the bytes received.

### Isochronous transfers and bulk streams

Isochronous transfers carry one buffer split into per-packet regions; after
completion each packet reports its actual length and status:

```go
buf := make([]byte, 3*1024)
it, err := h.SubmitIso(0x81, usb.DirectionIn, buf, []int{1024, 1024, 1024})
if err != nil {
    log.Fatal(err)
}
if err := it.Wait(ctx); err != nil {
    log.Fatal(err)
}
for i, p := range it.Packets() {
    data := it.PacketBuffer(i)[:p.ActualLength]
    fmt.Printf("packet %d: %d bytes, %v\n", i, p.ActualLength, p.Status)
    _ = data
}
```

Iso transfers are scheduled as soon as possible (Linux `USBDEVFS_URB_ISO_ASAP`).
Packet lengths must be non-negative, and on macOS at most 65535. `Packets`
returns a copy, and `PacketBuffer` returns nil for an out-of-range index.

USB 3.0 bulk streams are allocated per endpoint, then addressed by stream id on
submit:

```go
n, _ := h.AllocStreams(16, []int{0x81, 0x02}) // up to 16 streams; n actually allocated
defer h.FreeStreams([]int{0x81, 0x02})

t, _ := h.SubmitBulkStream(0x81, usb.DirectionIn, 1 /* stream id */, buf)
_, _ = t.Wait(ctx)
```

Use `WithAutoDetachKernelDriver()` to have `ClaimInterface` detach a bound kernel
driver automatically (and `Close` reattach it). `Close` reattaches only a driver
that was actually bound, so an interface you left unbound stays unbound. On
macOS this captures the whole device, as `DetachKernelDriver` does there:

```go
h, err := dev.Open(usb.WithAutoDetachKernelDriver())
```

### Buffer reuse and zero-copy

Transfers hand the kernel your buffer's pointer directly — there is no userspace
copy. Two facilities reduce allocation further in high-throughput loops:

- `usb.BufferPool` recycles fixed-size data buffers via `sync.Pool`; a warm
  `Get`/`Put` cycle allocates nothing:

  ```go
  pool := usb.NewBufferPool(64 * 1024)
  buf := pool.Get()
  defer pool.Put(buf)
  n, _ := h.BulkTransfer(ctx, 0x81, usb.DirectionIn, buf)
  _ = n
  ```

- `AllocDMABuffer` maps kernel transfer memory (mmap on the device fd) the host
  controller can DMA into directly, avoiding the kernel's internal bounce copy
  where the controller supports it. Release it with `FreeDMABuffer`, and fall back
  to an ordinary buffer when allocation is unsupported:

  ```go
  buf, err := h.AllocDMABuffer(64 * 1024)
  if err != nil {
      buf = make([]byte, 64*1024) // kernel performs its usual internal copy
  } else {
      defer h.FreeDMABuffer(buf)
  }
  n, _ := h.BulkTransfer(ctx, 0x81, usb.DirectionIn, buf)
  _ = n
  ```

The asynchronous submit path also recycles its URB structures internally (a
per-handle `sync.Pool`), so steady-state bulk/interrupt streaming makes no
per-transfer URB allocation.

### Device management

Beyond claiming interfaces and transfers, a handle exposes the rest of the usbfs
device-management ioctls:

```go
h.SetConfiguration(ctx, 1)          // select a configuration by bConfigurationValue
cfg, _ := h.ActiveConfiguration(ctx)

h.DetachKernelDriver(ctx, 0)        // disconnect a bound driver (reattached on Close)
h.AttachKernelDriver(ctx, 0)        // reattach it explicitly

h.Reset(ctx)                        // USB port reset; re-enumerates the device

// Hub handles: claim a downstream port and inspect the port map.
h.ClaimPort(ctx, 3)                 // 1-based
hpi, _ := h.HubPortInfo(ctx)        // hpi.Ports[i] = devnum on port i+1

ci, _ := h.ConnectInfo(ctx)         // ci.DevNum, ci.LowSpeed

// Sandbox a descriptor: irreversibly restrict the handle to interface 0 only.
h.DropPrivileges(ctx, 1<<0)
```

`Capabilities` returns a mask of the `Cap*` constants (the usbfs
`USBDEVFS_CAP_*` bits). Of the methods above, `SetConfiguration`,
`ActiveConfiguration`, `Reset`, `ConnectInfo`, `HubPortInfo`, and the
kernel-driver methods work on macOS, the last capturing the whole device;
`ClaimPort`, `DropPrivileges`, and the DMA-buffer methods return
`ErrUnsupported` there.

`Reset` re-enumerates the device: if its descriptors are unchanged the handle
stays usable, otherwise the reset fails (the device looks disconnected) and you
should `Close` and reopen. `DropPrivileges` is a one-way operation — once
dropped, privileges can only be narrowed further, never restored.

### Descriptors and strings

Each enumerated device carries its parsed descriptor tree in `dev.Descriptor`:
the device descriptor, configurations, interfaces (grouped alternate settings),
endpoints, and any class/vendor-specific descriptors preserved as raw `Extra`
bytes. Look configurations up with `dev.ConfigDescriptor(index)` or
`dev.ConfigDescriptorByValue(value)`.

String descriptors are read live from an open handle:

```go
mfr, _ := h.ManufacturerString(ctx)
product, _ := h.ProductString(ctx)
serial, _ := h.SerialNumberString(ctx)
s, _ := h.StringDescriptor(ctx, index, 0x0409) // explicit language ID
```

`h.BOSDescriptor(ctx)` fetches the Binary Object Store (device capabilities) for
USB 2.1+/3.x devices. Each `DeviceCapability` keeps its raw `Data`, and the common
types are additionally decoded into typed fields — `USB2Ext` (LPM support),
`SuperSpeed` (supported speeds, U1/U2 exit latencies), `ContainerID` (the 128-bit
UUID), and `SuperSpeedPlus` (sublink speed attributes). The typed field is nil for
unrecognized capability types or payloads too short to decode.

### Hotplug

`Context.HotplugEvents()` returns a channel of device arrival/removal events (from
kernel netlink uevents on Linux, IOKit matching notifications on macOS). Only
future events are delivered — devices already present when you subscribe are not
replayed. Filter in your own loop:

```go
ch, err := usbCtx.HotplugEvents()
if errors.Is(err, usb.ErrHotplugUnsupported) {
    // needs CAP_NET_ADMIN; fall back to periodic EnumerateDevices
} else if err != nil {
    log.Fatal(err)
}
for ev := range ch { // closed by usbCtx.Close()
    if ev.Type == usb.DeviceArrived {
        fmt.Printf("arrived: %04x:%04x at %s\n", ev.VendorID, ev.ProductID, ev.Path)
    }
}
```

On Linux, binding the kernel uevent socket requires **CAP_NET_ADMIN/root** (the
only unprivileged source is libudev, which this library avoids) and otherwise
returns `ErrHotplugUnsupported`; macOS needs no special privileges. When events
are lost — the consumer fell behind its 16-event buffer, or on Linux the kernel's
netlink buffer overflowed (`ENOBUFS`) — the channel receives a
`usb.HotplugEventsLost` event once there is room; re-enumerate then to resync.
(On macOS, `ev.Path` is `iokit://<locationID>` rather than a `/dev` node.)

On Linux an arrival comes straight from the kernel, which can be before udev has
created the `/dev/bus/usb` node or set its permissions, so an immediate `Open` may
fail with `ErrNoDevice` or `ErrAccess`; retry it briefly.

## CLI

`cmd/lsusb` lists connected devices in the familiar `lsusb` one-line-per-device
format, resolving names from the `usb.ids` database, then udev's compiled hwdb
(the same fallback the system `lsusb` uses when `usb.ids` is absent — common on
minimal installs), and finally the device's own manufacturer/product strings:

```console
$ go run ./cmd/lsusb
Bus 001 Device 001: ID 1d6b:0002 Linux Foundation 2.0 root hub
Bus 001 Device 002: ID 0557:7000 ATEN International Co., Ltd Hub
Bus 001 Device 003: ID 152d:1561 JMicron Technology Corp. JMS561U two ports SATA 6Gb/s bridge
Bus 002 Device 001: ID 1d6b:0003 Linux Foundation 3.0 root hub
```

It can also print the bus topology as a tree (like `lsusb -t`):

```console
$ go run ./cmd/lsusb -t
/:  Bus 001.Port 001: Dev 001, Class=root_hub, Driver=xhci_hcd/16p, 480M
    |__ Port 007: Dev 002, If 0, Class=Hub, Driver=hub/4p, 480M
        |__ Port 001: Dev 004, If 0, Class=Human Interface Device, Driver=usbhid, 1.5M
    |__ Port 013: Dev 003, If 0, Class=Mass Storage, Driver=uas, 480M
/:  Bus 002.Port 001: Dev 001, Class=root_hub, Driver=xhci_hcd/10p, 5000M
```

Flags:

- `-t` — print the device tree (root hubs plus one line per interface, like `lsusb -t`).
- `-v` — verbose: a readable hierarchical dump (device → interfaces → endpoints →
  children, with resolved names, drivers, device nodes, and power/wakeup) instead
  of the one-line list.
- `-ids <path>` — use a specific `usb.ids` file (default: search the standard locations).
- `-hwdb <path>` — use a specific udev `hwdb.bin` as the name fallback (default:
  search the standard locations). hwdb supplies vendor/product names only; class
  names (`-v`/`-t`) still require a `usb.ids` database.
- `-vid <id> -pid <id>` — also open the matching device and print read-only details
  (speed, capabilities, active configuration, manufacturer/product/serial strings,
  each interface's driver, the full descriptor tree, and, for USB 2.01 and later,
  the BOS capabilities). The output is the same on Linux and macOS:

```bash
go run ./cmd/lsusb -vid 0x0557 -pid 0x7000
```

## Testing

Unit tests run without hardware. The public package exercises device-open and
transfer logic through an injectable seam (`openDevice`) with a fake device, on
Linux a fake usbfs device and on macOS a fake IOKit device and interfaces; the
low-level `usbfs` layer swaps its `ioctl` seam for a fake to verify every method's
request-building, and enumeration is tested against on-disk/in-memory sysfs trees:

```bash
go test ./...
```

CI (`.github/workflows/ci.yml`) runs gofmt, `go vet` (with and without `usbhw`),
`go test -race`, a cross-compile for other Linux architectures, and
`golangci-lint`; a nightly workflow runs the `qemu-test` integration suite.

Integration tests that drive the real kernel USB stack (sysfs, `/dev/bus/usb`
ioctls, the URB submit/reap/epoll engine, iso, streams) are guarded by the
`usbhw` build tag so they never touch a normal machine's hardware. They
**discover** the device they need by enumeration and `t.Skip` when it is absent.
The QEMU-driven suite lives in `internal/qemutest` (black-box, public API only).

On a Linux host with a real accessible device:

```bash
go test -tags usbhw ./...   # point USB_TEST_DEV=/dev/bus/usb/BBB/DDD at a device
```

### Testing with `qemu-test` (no hardware, runs from macOS too)

[`qemu-test`](https://samuelks.com/qemu-test) is a `go test -exec` wrapper:
`go test` cross-compiles the test package for Linux, and `qemu-test` boots a VM
with QEMU-emulated USB devices, runs the test binary there as root, and returns
its exit status. So the `usbhw` suite runs without any physical hardware or
Linux host. `qemu-test test [vm flags] -- [go test flags]` sets
`GOOS`/`GOARCH`/`CGO_ENABLED` and runs `go test -exec`. VM flags add
controllers/devices with `-qemu.device`, other qemu args (drive/audio backings)
with `-qemu.arg`, and guest kernel modules with `-module`; everything after
`--` goes to `go test`. Each test self-selects by the device present:

```bash
# Foundation + interrupt + kernel-driver detach/attach (HID)
qemu-test test -module xhci_pci -module usbhid \
    -qemu.device qemu-xhci,id=xhci -qemu.device usb-kbd,bus=xhci.0 \
    -- -tags usbhw -v ./internal/qemutest

# Bulk IN+OUT round trip, sync and async (mass storage; needs a backing drive)
dd if=/dev/zero of=/tmp/disk.img bs=1m count=16
qemu-test test -module xhci_pci -qemu.device qemu-xhci,id=xhci \
    -qemu.arg "-drive if=none,id=d0,file=/tmp/disk.img,format=raw" \
    -qemu.device usb-storage,bus=xhci.0,drive=d0 \
    -- -tags usbhw -v ./internal/qemutest

# Isochronous (usb-audio)
qemu-test test -module xhci_pci -qemu.device qemu-xhci,id=xhci \
    -qemu.arg "-audiodev none,id=snd0" \
    -qemu.device usb-audio,bus=xhci.0,audiodev=snd0 \
    -- -tags usbhw -v ./internal/qemutest

# Hotplug arrive/leave (the test QMP-adds/removes the device itself, so attach
# only the controller; qemu-test forwards [QMP] lines to QEMU's monitor)
qemu-test test -module xhci_pci -module usbhid -qemu.device qemu-xhci,id=xhci \
    -- -tags usbhw -v -run TestHotplugArriveAndLeave ./internal/qemutest
```

`-arch <goarch>` (a VM flag) picks the guest architecture, e.g. `-arch ppc64`
for a big-endian run. The VM's wall-clock limit is the `go test -timeout`
plus 1m.

`run-qemu-tests.sh` runs the whole `usbhw` suite for you: it boots one VM per
device class (HID, mass storage, audio, UAS, and a controller-only run for
hotplug), creates the backing disk image the storage/UAS scenarios need, scopes
each run to the matching tests, and prints a pass/fail summary (non-zero exit on
any failure). Arguments before `--` are forwarded to every scenario as
`qemu-test` VM flags, arguments after it as `go test` flags, and `SCENARIOS`
selects a subset:

```bash
./run-qemu-tests.sh                       # all scenarios
./run-qemu-tests.sh -v                    # verbose qemu-test (boot console) output
./run-qemu-tests.sh -arch ppc64           # big-endian guest
./run-qemu-tests.sh -- -timeout 15m       # longer go test timeout
SCENARIOS="hid hotplug" ./run-qemu-tests.sh
```
