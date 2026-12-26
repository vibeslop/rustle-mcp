//go:build unix

package tunnel

import (
	"os"

	"golang.org/x/sys/unix"
)

// lock takes the file for this process, or fails at once when another holds it. It ends with
// the process, however that ends.
func lock(f *os.File) error { return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) }
