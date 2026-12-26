package h264

import "github.com/vibeslop/rustle-mcp/v2/internal/codec/bitstream"

// Order returns a function that takes the samples of a stream in decoding order, each cut
// short after its first slice's header if need be, and says where each belongs in display
// order, and whether the count starts afresh with it. It is for files that don't say.
func Order(config []byte) func(sample []byte) (order int64, fresh bool) {
	made, err := New(config)
	if err != nil {
		made, _ = New(nil)
	}
	d := made.(*decoder)
	last := int64(0)
	return func(sample []byte) (order int64, fresh bool) {
		order = last
		found := false
		bitstream.Each(sample, d.lengths, func(nal []byte) {
			switch kind := nal[0] & 31; kind {
			case 7, 8:
				_ = d.parameters(nal)
			case 1, 5:
				if found {
					return
				}
				s, err := d.header(newReader(bitstream.Unescape(nil, nal[1:])), int(nal[0]>>5&3), kind == 5)
				if err != nil || s == nil {
					return
				}
				found, fresh = true, s.idr
				order = int64(place(d.order(s), s.part))
				d.lastNumber = s.frameNum
				for _, c := range s.marking {
					if c.op == 5 {
						fresh = true
						d.pocMSB, d.pocLSB, d.frameOffset, d.lastNumber = 0, 0, 0, 0
						order = 0
					}
				}
			}
		})
		last = order
		return order, fresh
	}
}
