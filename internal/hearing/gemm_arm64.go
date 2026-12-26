package hearing

// kernel is in gemm_arm64.s: NEON, which every arm64 processor has.
//
//go:noescape
func kernel(k int, a, b, c *float32, stride int)
