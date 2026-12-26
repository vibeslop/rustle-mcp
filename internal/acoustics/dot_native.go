//go:build arm64 || amd64

package acoustics

func init() { fullDot = printDot }

//go:noescape
func printDot(a, b *[192]byte) int
