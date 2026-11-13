//go:build linux && (mips || mipsle || mips64 || mips64le || mips64p32 || mips64p32le || ppc || ppc64 || ppc64le || sparc || sparc64)

package usbfs

// Golden ioctl numbers for the PowerPC/MIPS/SPARC encoding, one per direction,
// used by TestIoctlnumEncoding. Direction bits are three bits at bit 29:
// _IOC_NONE=1, _IOC_READ=2, _IOC_WRITE=4. Note _IOWR coincides with the
// asm-generic value (6<<29 == 3<<30 == 0xc0000000), but _IO/_IOR/_IOW do not.
const (
	goldenIO   = 0x20005514 // _IO('U', 20)
	goldenIOR  = 0x40085504 // _IOR('U', 4, [8]byte)
	goldenIOW  = 0x8004551e // _IOW('U', 30, [4]byte)
	goldenIOWR = 0xc0185500 // _IOWR('U', 0, [0x18]byte)
)
