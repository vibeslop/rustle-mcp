package tunnel

import (
	"os"

	"golang.org/x/sys/windows"
)

// lock takes the file for this process, or fails at once when another holds it. It ends with
// the process, however that ends.
func lock(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
}
