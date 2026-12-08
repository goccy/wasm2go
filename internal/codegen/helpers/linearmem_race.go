//go:build (linux || darwin) && race

package helpers

import (
	"syscall"
	"unsafe"
)

// Under the race detector the Go heap lives in [raceHeapStart,
// raceHeapEnd): the runtime places it there for the detector
// (runtime.mallocinit), and instrumented code that touches an address
// between the lowest and the highest heap address looks it up in shadow
// memory that exists only for the heap's own pages. A mapping in that
// window would be touched by instrumented code (the embedder's, and the
// helpers' copies into a memory) and end the process there; it would also
// stand in the way of the heap, which has nowhere else to grow.
const (
	raceHeapStart = 0x00c000000000
	raceHeapEnd   = 0x00e000000000
)

// mapAddressSpace is syscall.Mmap of length bytes from offset 0 of fd,
// outside the race detector's heap window. The kernel chooses the
// address, and there is no portable way to ask it for another one, so a
// mapping that falls into the window is kept until one falls outside and
// then unmapped: the mappings kept are disjoint and each holds part of the
// window, so the window's free space runs out after at most its size over
// length of them. They stand in the heap's way for the few system calls
// that takes.
func mapAddressSpace(fd, length, prot, flags int) ([]byte, error) {
	var kept [][]byte
	defer func() {
		for _, mem := range kept {
			_ = syscall.Munmap(mem)
		}
	}()
	for {
		mem, err := syscall.Mmap(fd, 0, length, prot, flags)
		if err != nil {
			return nil, err
		}
		start := uintptr(unsafe.Pointer(unsafe.SliceData(mem)))
		if start >= raceHeapEnd || start+uintptr(length) <= raceHeapStart {
			return mem, nil
		}
		kept = append(kept, mem)
	}
}
