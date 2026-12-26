package hearing

import "unsafe"

// These are in conv_amd64.s. count is in lanes of 16 values and at least 1.

//go:noescape
func depthwiseAVX2(count, taps int, offsets *int, x, weights, y *float32)

//go:noescape
func reluAVX2(count int, x, bias *float32)

//go:noescape
func swishAVX2(count int, x, bias *float32)

//go:noescape
func addAVX2(count int, x, y *float32)

func depthwise(count, taps int, offsets *int, x, weights, y *float32) {
	if avx2 {
		depthwiseAVX2(count, taps, offsets, x, weights, y)
		return
	}
	depthwiseAny(count, taps, offsets, x, weights, y)
}

func relu(count int, x, bias *float32) {
	if avx2 {
		reluAVX2(count, x, bias)
		return
	}
	reluGo(unsafe.Slice(x, count*kernelCols), unsafe.Slice(bias, count*kernelCols))
}

func swish(count int, x, bias *float32) {
	if avx2 {
		swishAVX2(count, x, bias)
		return
	}
	swishGo(unsafe.Slice(x, count*kernelCols), unsafe.Slice(bias, count*kernelCols))
}

func add(count int, x, y *float32) {
	if avx2 {
		addAVX2(count, x, y)
		return
	}
	addGo(unsafe.Slice(x, count*kernelCols), unsafe.Slice(y, count*kernelCols))
}
