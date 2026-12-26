package hearing

import (
	"encoding/binary"
	"math"
)

// tensors reads the numbers of a weights file one after another.
type tensors struct{ file []byte }

func (r *tensors) vector(n int) []float32 {
	v := make([]float32, n)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(r.file[i*4:]))
	}
	r.file = r.file[n*4:]
	return v
}

// Each row in the file has one scale and signed 8-bit weights.
// Expand straight into panels. A separate float matrix would allocate
// another copy of every layer each time the server wakes up.
func (r *tensors) matrix(out, in int) packed {
	var p packed
	p.reset(in, out)
	for o, scale := range r.vector(out) {
		panel := o / kernelCols * kernelCols * in
		column := panel + o%kernelCols
		for i, q := range r.file[o*in : (o+1)*in] {
			p.data[column+i*kernelCols] = float32(int8(q)) * scale
		}
	}
	r.file = r.file[out*in:]
	return p
}

// linear is a fully connected layer: x times weights, plus bias.
type linear struct {
	weights packed
	bias    []float32
}

func (r *tensors) linear(out, in int) linear {
	return linear{r.matrix(out, in), r.vector(out)}
}

func (l *linear) apply(dst, x []float32, rows int, w *workspace) {
	n := l.weights.n
	w.scratch = multiply(dst, n, x, l.weights.k, rows, &l.weights, w.scratch)
	for r := range rows {
		row := dst[r*n : r*n+n]
		for i, b := range l.bias {
			row[i] += b
		}
	}
}
