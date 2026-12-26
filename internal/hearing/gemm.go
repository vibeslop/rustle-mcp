package hearing

// The model spends nearly all its time multiplying small float32 matrices, so that one
// operation has an assembly kernel for arm64 and amd64 (gemm_*.s) and a Go fallback. Go's
// own simd package would do, but it needs GOEXPERIMENT=simd, which `go install` and the
// users who build Rustle don't set.

const (
	kernelRows = 4
	kernelCols = 16
)

// packed is the right-hand matrix of a product, k rows by n columns, cut into panels of
// kernelCols columns stored row by row; the last panel is padded with zeros.
type packed struct {
	k, n int
	data []float32
}

func (p *packed) reset(k, n int) {
	p.k, p.n = k, n
	size := (n + kernelCols - 1) / kernelCols * kernelCols * k
	if cap(p.data) < size {
		p.data = make([]float32, size)
	}
	p.data = p.data[:size]
}

// pack stores b, k rows by n columns with the given stride.
func (p *packed) pack(b []float32, stride, k, n int) {
	p.reset(k, n)
	at := 0
	for j := 0; j < n; j += kernelCols {
		width := min(kernelCols, n-j)
		for i := range k {
			row := p.data[at : at+kernelCols]
			copy(row, b[i*stride+j:i*stride+j+width])
			clear(row[width:])
			at += kernelCols
		}
	}
}

// packTransposed stores the transpose of b, n rows by k columns with the given stride.
func (p *packed) packTransposed(b []float32, stride, k, n int) {
	p.reset(k, n)
	for j := 0; j < n; j += kernelCols {
		panel := p.data[j*k : (j+kernelCols)*k]
		width := min(kernelCols, n-j)
		if width < kernelCols {
			clear(panel)
		}
		for c := range width {
			row := b[(j+c)*stride : (j+c)*stride+k]
			for i, v := range row {
				panel[i*kernelCols+c] = v
			}
		}
	}
}

// A platform with a matrix unit can supply a larger kernel at startup.
// Small products cost less than switching modes on the processor.
var largeProduct func(dst []float32, dstStride int, a []float32, aStride, m int, b *packed, scratch []float32) ([]float32, bool)

// multiply sets dst (m rows by b.n columns) to a (m rows by b.k columns)
// times b. Return the space used to transpose rows of a for reuse.
func multiply(dst []float32, dstStride int, a []float32, aStride, m int, b *packed, scratch []float32) []float32 {
	if largeProduct != nil && m >= 12 && b.n >= 32 && b.k >= 16 && m*b.n*b.k >= 128*1024 {
		if space, ok := largeProduct(dst, dstStride, a, aStride, m, b, scratch); ok {
			return space
		}
	}
	return multiplySmall(dst, dstStride, a, aStride, m, b, scratch)
}

func multiplySmall(dst []float32, dstStride int, a []float32, aStride, m int, b *packed, scratch []float32) []float32 {
	k := b.k
	if m == 0 || k == 0 {
		return scratch
	}
	if cap(scratch) < k*kernelRows {
		scratch = make([]float32, k*kernelRows)
	}
	scratch = scratch[:k*kernelRows]
	var edge [kernelRows * kernelCols]float32
	for i := 0; i < m; i += kernelRows {
		rows := min(kernelRows, m-i)
		if rows == kernelRows {
			r0, r1, r2, r3 := a[i*aStride:][:k], a[(i+1)*aStride:][:k], a[(i+2)*aStride:][:k], a[(i+3)*aStride:][:k]
			for x := range k {
				s := scratch[x*4 : x*4+4 : x*4+4]
				s[0], s[1], s[2], s[3] = r0[x], r1[x], r2[x], r3[x]
			}
		} else {
			clear(scratch)
			for r := range rows {
				for x, v := range a[(i+r)*aStride:][:k] {
					scratch[x*4+r] = v
				}
			}
		}
		for j := 0; j < b.n; j += kernelCols {
			panel := b.data[j*k : (j+kernelCols)*k]
			width := min(kernelCols, b.n-j)
			if rows == kernelRows && width == kernelCols {
				at := dst[i*dstStride+j : (i+3)*dstStride+j+kernelCols]
				kernel(k, &scratch[0], &panel[0], &at[0], dstStride)
				continue
			}
			kernel(k, &scratch[0], &panel[0], &edge[0], kernelCols)
			for r := range rows {
				copy(dst[(i+r)*dstStride+j:][:width], edge[r*kernelCols:])
			}
		}
	}
	return scratch
}

// kernelGo is the kernel in Go: c, kernelRows rows of kernelCols with the given stride,
// becomes a (k columns of 4) times b (k rows of 16).
func kernelGo(k int, a, b []float32, c []float32, stride int) {
	var sum [kernelRows * kernelCols]float32
	for x := range k {
		as := a[x*kernelRows : x*kernelRows+kernelRows]
		bs := b[x*kernelCols : x*kernelCols+kernelCols : x*kernelCols+kernelCols]
		for r, v := range as {
			row := sum[r*kernelCols : r*kernelCols+kernelCols : r*kernelCols+kernelCols]
			for i, w := range bs {
				row[i] += v * w
			}
		}
	}
	for r := range kernelRows {
		copy(c[r*stride:][:kernelCols], sum[r*kernelCols:])
	}
}
