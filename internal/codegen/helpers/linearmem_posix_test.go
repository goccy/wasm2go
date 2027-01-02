//go:build (linux || darwin) && !386 && !arm && !mips && !mipsle

package helpers

import (
	"errors"
	"fmt"
	"math"
	"os"
	"syscall"
	"testing"
	"unsafe"
)

func TestMapLinearMemoryIsGuarded(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "image")
	if err != nil {
		t.Fatal(err)
	}
	closeOnCleanup(t, f)
	if err := f.Truncate(2 * page); err != nil {
		t.Fatal(err)
	}
	mem, err := mapLinearMemory(int(f.Fd()), 2*page, syscall.MAP_PRIVATE)
	if err != nil {
		t.Fatal(err)
	}
	if len(mem) != 2*page || cap(mem) != 2*page {
		t.Fatalf("mapping len/cap = %d/%d, want %d", len(mem), cap(mem), 2*page)
	}
	mem[2*page-1] = 1
	m := &Module{memory: mem, M: unsafe.Pointer(unsafe.SliceData(mem))}
	if got := faultAt(m, 2*page); got != (memoryOutOfBounds{}) {
		t.Fatalf("read past the mapping: got %v, want the out-of-bounds trap", got)
	}
	// Releasing through a shortened slice still returns the whole
	// reservation; a second release finds nothing mapped there.
	if err := unmapLinearMemory(mem[:page]); err != nil {
		t.Fatalf("releasing the mapping: %v", err)
	}
	if err := unmapLinearMemory(mem); err == nil {
		t.Fatal("the reservation was still mapped after release")
	}

	// A mapping longer than the memory's limit is cut to it.
	long, err := mapLinearMemory(int(f.Fd()), int(linearMemoryLimit)+page, syscall.MAP_PRIVATE)
	if err != nil {
		t.Fatal(err)
	}
	if uint64(len(long)) != linearMemoryLimit {
		t.Errorf("mapping len = %d, want the limit %d", len(long), uint64(linearMemoryLimit))
	}
	if err := unmapLinearMemory(long); err != nil {
		t.Fatal(err)
	}
}

// requireErrno requires that err wraps errno, whose text follows doing in its.
func requireErrno(t *testing.T, err error, doing string, errno syscall.Errno) {
	t.Helper()
	if want := doing + ": " + errno.Error(); err == nil || err.Error() != want || !errors.Is(err, errno) {
		t.Errorf("got the error %v, want %s", err, want)
	}
}

func TestLinearMemoryErrors(t *testing.T) {
	_, _, err := newLinearMemory(page, 1<<62)
	requireErrno(t, err, "reserving linear memory", syscall.ENOMEM)
	_, mem, err := newLinearMemory(page, linearMemoryLimit)
	if err != nil {
		t.Fatal(err)
	}
	// Neither starts on a page of the host.
	requireErrno(t, commitLinearMemory(mem, 1, 2), "committing linear memory", syscall.EINVAL)
	requireErrno(t, decommitLinearMemory(mem, 1, 2), "closing linear memory", syscall.EINVAL)
	releaseLinearMemory(mem)
	for _, mem := range [][]byte{mem, nil} {
		want := fmt.Sprintf("releasing linear memory: %p is not the start of a linear memory mapping", mem)
		if err := unmapLinearMemory(mem); err == nil || err.Error() != want {
			t.Errorf("got the error %v, want %s", err, want)
		}
	}
	const tooLong = "a linear memory of 18446744073709551615 bytes is larger than this host's address space"
	if _, err := heapLinearMemory(math.MaxUint64, 0); err == nil || err.Error() != tooLong {
		t.Errorf("got the error %v, want %s", err, tooLong)
	}
}

func TestMapLinearMemoryErrors(t *testing.T) {
	if _, err := mapLinearMemory(-1, page, syscall.MAP_PRIVATE); err == nil {
		t.Fatal("mapping an invalid descriptor succeeded")
	}
	const empty = "linear memory of 0 bytes cannot be mapped"
	if _, err := mapLinearMemory(-1, 0, syscall.MAP_PRIVATE); err == nil || err.Error() != empty {
		t.Fatalf("mapping an empty memory: %v, want %s", err, empty)
	}
	// A shared mapping of a read-only descriptor reserves fine but cannot be
	// made writable: the commit fails and the reservation is released.
	f, err := os.CreateTemp(t.TempDir(), "image")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(page); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := os.Open(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	closeOnCleanup(t, ro)
	_, err = mapLinearMemory(int(ro.Fd()), page, syscall.MAP_SHARED)
	requireErrno(t, err, "committing linear memory", syscall.EACCES)
}

func closeOnCleanup(t *testing.T, f *os.File) {
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	})
}

func TestAdoptCallerMemoryTakesMappingInPlace(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "image")
	if err != nil {
		t.Fatal(err)
	}
	closeOnCleanup(t, f)
	if err := f.Truncate(2 * page); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{9}, page); err != nil {
		t.Fatal(err)
	}
	mem, err := mapLinearMemory(int(f.Fd()), 2*page, syscall.MAP_PRIVATE)
	if err != nil {
		t.Fatal(err)
	}
	takenInPlace(t, mem)
}
