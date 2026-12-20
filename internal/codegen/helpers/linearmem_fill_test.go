//go:build (linux || darwin) && !386 && !arm && !mips && !mipsle

package helpers

import (
	"bytes"
	"os"
	"syscall"
	"testing"
	"unsafe"
)

// residentPages reports, page by page, whether b's pages hold memory.
func residentPages(t *testing.T, b []byte) []byte {
	t.Helper()
	page := syscall.Getpagesize()
	vec := make([]byte, (len(b)+page-1)/page)
	_, _, errno := syscall.Syscall(syscall.SYS_MINCORE, uintptr(unsafe.Pointer(unsafe.SliceData(b))), uintptr(len(b)), uintptr(unsafe.Pointer(unsafe.SliceData(vec))))
	if errno != 0 {
		t.Fatalf("mincore: %v", errno)
	}
	return vec
}

// A large zero fill over the instance's own reservation zeroes exactly the
// bytes it names and leaves the whole pages inside them without memory.
func TestZeroFillGivesPagesBack(t *testing.T) {
	for _, mem64 := range []bool{false, true} {
		const size = 4 << 20
		m := newReservedModule(t, size)
		for i := range m.memory {
			m.memory[i] = 0xaa
		}
		const dst, n = 12345, 3<<20 + 77
		if mem64 {
			memoryFill64(m, dst, 0, n)
		} else {
			memoryFill(m, dst, 0, n)
		}
		// Residency first: reading a page brings it back.
		page := syscall.Getpagesize()
		lo := (dst + page - 1) / page
		hi := (dst + n) / page
		for i, r := range residentPages(t, m.memory)[lo:hi] {
			if r&1 != 0 {
				t.Fatalf("mem64=%v: page %d of the fill is still resident", mem64, lo+i)
			}
		}
		for i, v := range m.memory {
			want := byte(0xaa)
			if i >= dst && i < dst+n {
				want = 0
			}
			if v != want {
				t.Fatalf("mem64=%v: byte %d = %#x, want %#x", mem64, i, v, want)
			}
		}
		releaseMemory(m)
	}
}

// A memory the constructor was handed is not the runtime's to remap: a zero
// fill over a shared file mapping must reach the file.
func TestZeroFillWritesAHandedMapping(t *testing.T) {
	const size = 4 << 20
	f, err := os.CreateTemp(t.TempDir(), "image")
	if err != nil {
		t.Fatal(err)
	}
	closeOnCleanup(t, f)
	if _, err := f.Write(bytes.Repeat([]byte{0xaa}, size)); err != nil {
		t.Fatal(err)
	}
	mem, err := mapLinearMemory(int(f.Fd()), size, syscall.MAP_SHARED)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseLinearMemory(mem)
	m := adoptedModule(mem, size, false)
	memoryFill64(m, 0, 0, size)
	got := make([]byte, size)
	if _, err := f.ReadAt(got, 0); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, make([]byte, size)) {
		t.Fatal("the zero fill did not reach the mapped file")
	}
}
