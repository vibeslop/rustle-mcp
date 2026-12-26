package hearing

import (
	"slices"
	"unsafe"
)

// Besides matrix products, the frame-level model spends its time on depthwise convolutions
// and activations. Each has a kernel in assembly (conv_*.s) and one in Go, and works on
// lanes: runs of kernelCols channels.

// lanes is how many runs of kernelCols hold n channels.
func lanes(n int) int { return (n + kernelCols - 1) / kernelCols }

// depthwiseGo sets each of count lanes of y to the sum over taps of x at that tap's offset,
// in values, times its weights. Weights are stored lane by lane, tap by tap.
func depthwiseGo(count, taps int, offsets []int, x, weights, y []float32) {
	for l := range count {
		var sum [kernelCols]float32
		for t := range taps {
			in := x[l*kernelCols+offsets[t]:][:kernelCols]
			by := weights[(l*taps+t)*kernelCols:][:kernelCols]
			for i, v := range in {
				sum[i] += v * by[i]
			}
		}
		copy(y[l*kernelCols:], sum[:])
	}
}

// reluGo sets x to max(0, x+bias).
func reluGo(x, bias []float32) {
	for i, b := range bias {
		x[i] = max(0, x[i]+b)
	}
}

// swishGo is the hard swish of x+bias: v * min(max(v+3, 0), 6) / 6.
func swishGo(x, bias []float32) {
	for i, b := range bias {
		v := x[i] + b
		x[i] = v * (min(max(v+3, 0), 6) * (1.0 / 6))
	}
}

// addGo adds y to x.
func addGo(x, y []float32) {
	for i, v := range y {
		x[i] += v
	}
}

// depthwiseAny is depthwiseGo for the pointers the assembly kernels take.
func depthwiseAny(count, taps int, offsets *int, x, weights, y *float32) {
	at := unsafe.Slice(offsets, taps)
	depthwiseGo(count, taps, at, unsafe.Slice(x, slices.Max(at)+count*kernelCols), unsafe.Slice(weights, count*taps*kernelCols), unsafe.Slice(y, count*kernelCols))
}
