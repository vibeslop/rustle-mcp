package hearing

import (
	"runtime"
	"syscall"
	"testing"
	"unsafe"
)

func TestMatrixKernelRestoresSignals(t *testing.T) {
	if largeProduct == nil {
		t.Skip("matrix extension unavailable")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	read := func() uint32 {
		var empty, current uint32
		if _, _, err := syscall.RawSyscall(syscall.SYS___PTHREAD_SIGMASK, 1, uintptr(unsafe.Pointer(&empty)), uintptr(unsafe.Pointer(&current))); err != 0 {
			t.Fatal(err)
		}
		return current
	}
	const m, k, n = 23, 71, 109
	var b packed
	b.reset(k, n)
	before := read()
	_, ok := multiplyTiles(make([]float32, m*n), n, make([]float32, m*k), k, m, &b, nil)
	if after := read(); after != before || !ok {
		t.Fatalf("used matrix unit %v, signal mask %#x became %#x", ok, before, after)
	}
}
