//go:build linux && !(mips || mipsle || mips64 || mips64le || mips64p32 || mips64p32le || ppc || ppc64 || ppc64le || sparc || sparc64)

package usbfs

// The asm-generic ioctl encoding, used by x86, arm, arm64, riscv, s390, loong and
// every other modern architecture:
//
//	[ dir:2 | size:14 | type:8 | nr:8 ]
//
// This is the default: any architecture outside the PowerPC, MIPS and SPARC
// family falls here, matching the kernel, where new ports use asm-generic.
const (
	iocNone     = 0
	iocWrite    = 1
	iocRead     = 2
	iocDirShift = 30
)
