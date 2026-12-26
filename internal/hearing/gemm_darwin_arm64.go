package hearing

import (
	"runtime"
	"syscall"
	"unsafe"
)

// Apple's matrix units can multiply sixteen rows by four existing panels
// at once. Check the actual vector length too: each panel is 16 floats.
func init() {
	sme, _ := syscall.SysctlUint32("hw.optional.arm.FEAT_SME")
	fp32, _ := syscall.SysctlUint32("hw.optional.arm.SME_F32F32")
	if sme == 1 && fp32 == 1 && vectorBytes() == 4*kernelCols {
		largeProduct = multiplyTiles
	}
}

func vectorBytes() int

//go:noescape
func outer(k int, scratch, b, dst *float32, stride, n, rows int, a *float32, step int)

// Darwin can lose the high lanes of a streaming register on return from
// a signal, including Go's preemption signal. Defer delivery only on this
// thread, for one product. Restore its exact mask before releasing it.
// If the thread cannot be protected, use the ordinary NEON kernel.
func multiplyTiles(dst []float32, dstStride int, a []float32, aStride, m int, b *packed, scratch []float32) ([]float32, bool) {
	const rows = 16
	k := b.k
	if cap(scratch) < k*rows {
		scratch = make([]float32, k*rows)
	}
	scratch = scratch[:k*rows]
	// Check even the last partial tile before entering assembly.
	_ = a[(m-1)*aStride+k-1]
	_ = dst[(m-1)*dstStride+b.n-1]
	_ = b.data[((b.n+kernelCols-1)/kernelCols)*kernelCols*k-1]
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const block, restore = 1, 3 // SIG_BLOCK, SIG_SETMASK
	var old uint32
	mask := ^uint32(0)
	if _, _, err := syscall.RawSyscall(syscall.SYS___PTHREAD_SIGMASK, block, uintptr(unsafe.Pointer(&mask)), uintptr(unsafe.Pointer(&old))); err != 0 {
		return scratch, false
	}
	defer func() {
		if _, _, err := syscall.RawSyscall(syscall.SYS___PTHREAD_SIGMASK, restore, uintptr(unsafe.Pointer(&old)), 0); err != 0 {
			panic("restoring thread signal mask: " + err.Error())
		}
	}()
	for i := 0; i < m; i += rows {
		outer(k, &scratch[0], &b.data[0], &dst[i*dstStride], dstStride, b.n, min(rows, m-i), &a[i*aStride], aStride)
	}
	return scratch, true
}
