//go:build linux && !(mips || mipsle || mips64 || mips64le || mips64p32 || mips64p32le || ppc || ppc64 || ppc64le || sparc || sparc64)

package usbfs

// Golden ioctl numbers for the asm-generic encoding (x86, arm, riscv, s390,
// loong, …), one per direction, used by TestIoctlnumEncoding. Direction bits are
// at bit 30: _IOC_NONE=0, _IOC_WRITE=1, _IOC_READ=2.
const (
	goldenIO   = 0x00005514 // _IO('U', 20)
	goldenIOR  = 0x80085504 // _IOR('U', 4, [8]byte)
	goldenIOW  = 0x4004551e // _IOW('U', 30, [4]byte)
	goldenIOWR = 0xc0185500 // _IOWR('U', 0, [0x18]byte)
)
