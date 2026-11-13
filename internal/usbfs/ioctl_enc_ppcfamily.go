//go:build linux && (mips || mipsle || mips64 || mips64le || mips64p32 || mips64p32le || ppc || ppc64 || ppc64le || sparc || sparc64)

package usbfs

// PowerPC, MIPS, SPARC and Alpha encode ioctls differently from asm-generic: the
// direction field is three bits at bit 29, the size field is 13 bits, and the
// direction values themselves differ:
//
//	[ dir:3 | size:13 | type:8 | nr:8 ]
//
// So every request number whose direction is not _IOWR differs here from its
// generic value, and using the generic one is rejected with ENOTTY. _IOWR numbers
// happen to coincide, since 3<<30 == 6<<29, which is why only the non-_IOWR
// ioctls fail when this encoding is skipped.
const (
	iocNone     = 1
	iocRead     = 2
	iocWrite    = 4
	iocDirShift = 29
)
