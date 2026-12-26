package hearing

// These are in conv_arm64.s. count is in lanes of 16 values and at least 1.

//go:noescape
func depthwise(count, taps int, offsets *int, x, weights, y *float32)

//go:noescape
func relu(count int, x, bias *float32)

//go:noescape
func swish(count int, x, bias *float32)

//go:noescape
func add(count int, x, y *float32)
