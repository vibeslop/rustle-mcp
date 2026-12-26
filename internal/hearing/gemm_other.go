//go:build !arm64 && !amd64

package hearing

import "unsafe"

func kernel(k int, a, b, c *float32, stride int) {
	kernelGo(k, unsafe.Slice(a, k*kernelRows), unsafe.Slice(b, k*kernelCols), unsafe.Slice(c, (kernelRows-1)*stride+kernelCols), stride)
}
