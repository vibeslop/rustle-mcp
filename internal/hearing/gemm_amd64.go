package hearing

import "unsafe"

//go:noescape
func kernelAVX2(k int, a, b, c *float32, stride int)
func cpuid(leaf, sub uint32) (a, b, c, d uint32)
func xgetbv() uint32

// avx2 is whether the processor has AVX2 and FMA, and the system saves their registers.
var avx2 = func() bool {
	if top, _, _, _ := cpuid(0, 0); top < 7 {
		return false
	}
	_, _, c, _ := cpuid(1, 0)
	const fma, osxsave, avx = 1 << 12, 1 << 27, 1 << 28
	if c&(fma|osxsave|avx) != fma|osxsave|avx || xgetbv()&6 != 6 {
		return false
	}
	_, b, _, _ := cpuid(7, 0)
	return b&(1<<5) != 0
}()

func kernel(k int, a, b, c *float32, stride int) {
	if avx2 {
		kernelAVX2(k, a, b, c, stride)
		return
	}
	kernelGo(k, unsafe.Slice(a, k*kernelRows), unsafe.Slice(b, k*kernelCols), unsafe.Slice(c, (kernelRows-1)*stride+kernelCols), stride)
}
