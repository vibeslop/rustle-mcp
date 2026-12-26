// Package codec is what Rustle's decoders have in common. Each format is a package below
// this one, written in Go from its specification, so that watching needs no other program.
package codec

import "errors"

// ErrUnsupported is a stream that is valid but uses a feature the decoder leaves out, such
// as interlacing. Decoders say which: fmt.Errorf("interlaced: %w", ErrUnsupported).
var ErrUnsupported = errors.New("not supported")

// ErrDamaged is a stream that breaks its format's rules.
var ErrDamaged = errors.New("damaged")

// Picture is a decoded frame in 4:2:0, or 4:4:4 if Whole, 8 bits a sample whatever the
// stream's own depth.
type Picture struct {
	// Y is Height rows of Width samples, StrideY apart; U and V are half as wide and high,
	// rounded up, StrideC apart. They are only read, and stay as they are until Release.
	Y, U, V          []byte
	StrideY, StrideC int
	Width, Height    int
	// PTS is the pts of the sample the picture came from.
	PTS int64
	// Matrix, Transfer and Primaries are the stream's codes (ISO/IEC 23091-2), 2 when it
	// doesn't say; Full is whether luma spans 0 to 255 instead of 16 to 235.
	Matrix, Transfer, Primaries int
	Full                        bool
	// Centred is whether a chroma sample lies amid the four luma samples it goes with, as in
	// JPEG, instead of level with the left ones.
	Centred bool
	// Whole is whether U and V are as large as Y.
	Whole bool
	// Interlaced is whether every other row may be of a later moment than the rest.
	Interlaced bool
	// Second is the pts of the sample the later rows came from, if they came in one of their
	// own and PTS isn't it; -1 or 0 when they didn't.
	Second int64
	// Aspect is a pixel's width and height, zeros when the stream doesn't say.
	Aspect [2]int
	// Release, when set, lets the decoder reuse the planes.
	Release func()
}

// Video decodes one stream. It is used by one goroutine at a time; a video is decoded in
// parallel by one decoder for each stretch between keyframes.
type Video interface {
	// Decode takes the next sample (access unit), in decoding order, and returns the pictures
	// that are now next in display order. With skip, a sample that no other depends on may
	// be dropped without decoding it, and any other sample is decoded without being returned.
	Decode(sample []byte, pts int64, skip bool) ([]*Picture, error)
	// Flush returns the pictures still held back, and readies the decoder for a keyframe
	// anywhere else in the stream.
	Flush() []*Picture
}

// Audio decodes one stream into samples from -1 to 1. Rate and Channels are known once the
// first packet is decoded.
type Audio interface {
	// Decode returns a slice for each channel, valid until the next call. A damaged packet
	// gives an error and silence of the packet's length; decoding goes on with the next.
	Decode(packet []byte) ([][]float32, error)
	Rate() int
	Channels() int
	// Reset forgets earlier packets, for a jump to elsewhere in the stream.
	Reset()
}
