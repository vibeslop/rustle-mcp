//go:build !arm64 && !amd64

package hearing

import "unsafe"

func depthwise(count, taps int, offsets *int, x, weights, y *float32) {
	depthwiseAny(count, taps, offsets, x, weights, y)
}

func relu(count int, x, bias *float32) {
	reluGo(unsafe.Slice(x, count*kernelCols), unsafe.Slice(bias, count*kernelCols))
}

func swish(count int, x, bias *float32) {
	swishGo(unsafe.Slice(x, count*kernelCols), unsafe.Slice(bias, count*kernelCols))
}

func add(count int, x, y *float32) {
	addGo(unsafe.Slice(x, count*kernelCols), unsafe.Slice(y, count*kernelCols))
}
