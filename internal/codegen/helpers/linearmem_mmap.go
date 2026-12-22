//go:build unix && !linux && !darwin

package helpers

import (
	"fmt"
	"math"
	"syscall"
)

// Unix hosts other than linux and darwin keep linear memory on the Go heap
// and map shared images without a reservation: nothing there confines an
// out-of-bounds guest access to the instance's own memory. See
// linearmem_guard.go for the guarded layout.

const linearMemoryReserve = linearMemoryLimit + linearMemoryGuard

const guardedLinearMemory = false

func newLinearMemory(minBytes, capBytes, limit uint64) (mem, reserve []byte, err error) {
	mem, err = heapLinearMemory(minBytes, capBytes)
	return mem, nil, err
}

// heapLinearMemory is newLinearMemory where the memory is on the Go heap: a
// slice minBytes long with capBytes capacity. An int counts a slice's bytes:
// a memory longer than that (2 GiB on a 32-bit host) is refused, which
// memory.grow reports as -1, and a capacity past it, room to grow into, is
// left out.
func heapLinearMemory(minBytes, capBytes uint64) ([]byte, error) {
	if minBytes > math.MaxInt {
		return nil, fmt.Errorf("a linear memory of %d bytes is larger than this host's address space", minBytes)
	}
	if capBytes > math.MaxInt {
		capBytes = minBytes
	}
	return make([]byte, minBytes, capBytes), nil
}

func commitLinearMemory(reserve []byte, from, to uint64) error { return nil }

// releaseLinearMemory unmaps a mapping from mapLinearMemory. A failure means
// the slice did not come from there, which is a bug, so it panics.
func releaseLinearMemory(mem []byte) {
	if err := unmapLinearMemory(mem); err != nil {
		panic("wasm2go: releasing linear memory: " + err.Error())
	}
}

// unmapLinearMemory is releaseLinearMemory for a caller that reports the
// failure itself.
func unmapLinearMemory(mem []byte) error { return syscall.Munmap(mem[:cap(mem)]) }

func mapLinearMemory(fd, length, flags int) ([]byte, error) {
	return syscall.Mmap(fd, 0, length, syscall.PROT_READ|syscall.PROT_WRITE, flags)
}

// isLinearMapping is false: no memory here is guarded, so a constructor
// takes every memory it is handed as it is.
func isLinearMapping([]byte) bool { return false }

func linearMappingReservation([]byte) ([]byte, bool) { return nil, false }

func decommitLinearMemory(reserve []byte, from, to uint64) error { return nil }

// zeroLinearPages reports false: no memory here is a reservation, so every
// zero fill is written.
func zeroLinearPages([]byte) bool { return false }
