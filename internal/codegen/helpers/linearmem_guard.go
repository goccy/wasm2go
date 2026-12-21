//go:build linux || darwin

package helpers

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

// linearMemoryReserve is the address space a linear memory occupies on a
// 64-bit host: the most the memory may grow to (linearMemoryLimit, a
// constant of the generated package: 4 GiB for wasm32, the translator's
// limit for memory64), plus a guard of linearMemoryGuard bytes. Where each
// instance has a limit of its own (linearMemoryInstanceLimit), a memory64
// access is compared with that limit, the instance's maxMem, and the
// reservation is only as long as it plus the guard (reservationLimit).
//
// A wasm32 load or store computes the linear-memory base plus a u32
// address plus a u32 static offset (< 8 GiB in all) and touches at most 16
// bytes from there, so it always lands inside this range. A memory64
// access is compared with linearMemoryLimit first (see codegen's
// memReservedBound), and its static offset plus width, at most the guard,
// keeps it inside too. Only the instance's own pages are readable and
// writable; every other page in the range faults, and the export entry
// points turn that fault into the out-of-bounds trap (see
// memoryAccessTrap). No access the generated code can make reaches outside
// the instance's own memory.
//
// The reservation is address space, not memory, but every instance takes
// one: a 47-bit address space holds about 16k wasm32 ones, and a host that
// limits the address space (RLIMIT_AS) refuses them sooner.
const linearMemoryReserve = linearMemoryLimit + linearMemoryGuard

// guardedLinearMemory reports whether linear memories live in a guarded
// reservation. The reservation needs a 64-bit address space; a 32-bit host
// keeps the plain heap allocation, which does not confine out-of-bounds
// accesses.
const guardedLinearMemory = unsafe.Sizeof(uintptr(0)) == 8

// newLinearMemory returns a linear memory of minBytes and the reservation
// that backs it, limit plus the guard long, or — on a host without one — a
// heap allocation with capBytes capacity and a nil reservation. A reserved
// memory never moves and is readable and writable exactly up to its length:
// commitLinearMemory extends that in place as it grows, as far as limit.
func newLinearMemory(minBytes, capBytes, limit uint64) (mem, reserve []byte, err error) {
	if !guardedLinearMemory {
		mem, err = heapLinearMemory(minBytes, capBytes)
		return mem, nil, err
	}
	// A shared memory is allocated at its ceiling, which a caller may set
	// past the limit; nothing beyond the limit is reachable.
	minBytes = min(minBytes, limit)
	size := limit + linearMemoryGuard
	reserve, err = mmapLinearMemory(-1, int(size), syscall.PROT_NONE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	if err != nil {
		return nil, nil, fmt.Errorf("reserving linear memory: %w", err)
	}
	if err := commitLinearMemory(reserve, 0, minBytes); err != nil {
		return nil, nil, errors.Join(err, releaseReservation(reserve))
	}
	return reserve[:minBytes:minBytes], reserve, nil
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

// commitLinearMemory makes reserve[from:to] readable and writable. The pages
// read as zero, as freshly grown wasm memory must.
func commitLinearMemory(reserve []byte, from, to uint64) error {
	if from == to {
		return nil
	}
	if err := syscall.Mprotect(reserve[from:to], syscall.PROT_READ|syscall.PROT_WRITE); err != nil {
		return fmt.Errorf("committing linear memory: %w", err)
	}
	return nil
}

// linearMappings records the length of every mapping this file made, by its
// base address: a release unmaps exactly that mapping, whatever length and
// capacity the slice it is handed has.
var linearMappings = struct {
	sync.Mutex
	length map[uintptr]int
}{length: map[uintptr]int{}}

// mmapLinearMemory maps length bytes from offset 0 of fd (mapAddressSpace)
// and records the mapping in linearMappings.
func mmapLinearMemory(fd, length, prot, flags int) ([]byte, error) {
	mem, err := mapAddressSpace(fd, length, prot, flags)
	if err != nil {
		return nil, err
	}
	linearMappings.Lock()
	linearMappings.length[uintptr(unsafe.Pointer(unsafe.SliceData(mem)))] = length
	linearMappings.Unlock()
	return mem, nil
}

// releaseLinearMemory returns a linear memory from newLinearMemory or
// mapLinearMemory to the OS — the whole mapping, whatever length the slice
// has. Unmapping a mapping this package made can only fail on a slice that
// did not come from it, so a failure is a bug and panics.
func releaseLinearMemory(mem []byte) {
	if err := releaseReservation(mem); err != nil {
		panic("wasm2go: " + err.Error())
	}
}

// isLinearMapping reports whether mem starts a mapping of this file's, so
// that a constructor may take it as an instance's memory in place: its
// pages past the memory fault, as the bounds of every access assume.
func isLinearMapping(mem []byte) bool {
	_, ok := linearMappingReservation(mem)
	return ok
}

// linearMappingReservation returns the whole mapping mem starts, when it
// is one of this file's: the reservation, which commitLinearMemory and
// decommitLinearMemory open and close page by page.
func linearMappingReservation(mem []byte) ([]byte, bool) {
	if len(mem) == 0 {
		return nil, false
	}
	base := unsafe.SliceData(mem)
	linearMappings.Lock()
	length, ok := linearMappings.length[uintptr(unsafe.Pointer(base))]
	linearMappings.Unlock()
	if !ok {
		return nil, false
	}
	return unsafe.Slice(base, length), true
}

// decommitLinearMemory makes reserve[from:to] inaccessible again, keeping
// what the pages hold: commitLinearMemory opens them as they were.
func decommitLinearMemory(reserve []byte, from, to uint64) error {
	if from >= to {
		return nil
	}
	if err := syscall.Mprotect(reserve[from:to], syscall.PROT_NONE); err != nil {
		return fmt.Errorf("closing linear memory: %w", err)
	}
	return nil
}

// unmapLinearMemory is releaseLinearMemory for a caller that reports the
// failure itself.
func unmapLinearMemory(mem []byte) error { return releaseReservation(mem) }

// releaseReservation unmaps the mapping that starts at mem's base, as long
// as linearMappings recorded it.
func releaseReservation(mem []byte) error {
	base := unsafe.SliceData(mem)
	linearMappings.Lock()
	length, ok := linearMappings.length[uintptr(unsafe.Pointer(base))]
	delete(linearMappings.length, uintptr(unsafe.Pointer(base)))
	linearMappings.Unlock()
	if !ok {
		return fmt.Errorf("releasing linear memory: %p is not the start of a linear memory mapping", base)
	}
	if err := syscall.Munmap(unsafe.Slice(base, length)); err != nil {
		return fmt.Errorf("releasing linear memory: %w", err)
	}
	return nil
}

// mapLinearMemory maps length bytes of the file fd (-1 for anonymous
// memory) as a linear memory: the start of a guarded reservation like
// newLinearMemory's, and everything past length faults. flags selects
// MAP_PRIVATE (copy-on-write instances, memory of an instance's own) or
// MAP_SHARED (in-place image builds). The returned slice is exactly length
// long and wide, or as long as the memory's limit where length is more:
// memory.grow never passes the limit, so nothing past it is reachable.
// Where each instance has a limit of its own, the reservation is length
// plus the guard: an instance on the memory takes its length as its
// limit (maxMem). Release it with releaseLinearMemory.
func mapLinearMemory(fd, length, flags int) ([]byte, error) {
	if length <= 0 {
		// Nothing could release a mapping that its slice cannot locate.
		return nil, fmt.Errorf("linear memory of %d bytes cannot be mapped", length)
	}
	if !guardedLinearMemory {
		return mmapLinearMemory(fd, length, syscall.PROT_READ|syscall.PROT_WRITE, flags)
	}
	if limit := linearMemoryLimit; uint64(length) > limit {
		length = int(limit)
	}
	size := linearMemoryReserve
	if linearMemoryInstanceLimit {
		size = uint64(length) + linearMemoryGuard
	}
	mem, err := mmapLinearMemory(fd, int(size), syscall.PROT_NONE, flags)
	if err != nil {
		return nil, err
	}
	if err := commitLinearMemory(mem, 0, uint64(length)); err != nil {
		return nil, errors.Join(err, releaseReservation(mem))
	}
	return mem[:length:length], nil
}

// zeroLinearPages zeroes b, a part of a reservation newLinearMemory made
// (private anonymous memory), by giving the whole pages it spans back to the
// host and writing only the partial pages at either end; the pages read as
// zero and hold no memory until they are touched again. It reports false,
// having changed nothing, when b spans no whole page or the host refuses;
// the caller then writes the zeros itself.
//
// Linux discards the pages (madvise MADV_DONTNEED), which zeroes private
// anonymous memory and leaves the pages as they were when it fails. darwin's
// MADV_DONTNEED keeps what the pages hold, so there fresh pages are mapped
// over them (MAP_FIXED), which replaces them in one step and, when it fails,
// leaves the old ones in place. Only darwin's mmap system call takes its
// arguments in registers on every 64-bit host this file builds for (linux
// s390x reads them from memory), so Linux never makes it.
func zeroLinearPages(b []byte) bool {
	if !guardedLinearMemory {
		// No reservation is made here.
		return false
	}
	page := uintptr(syscall.Getpagesize())
	start := uintptr(unsafe.Pointer(unsafe.SliceData(b)))
	lo := (start+page-1)&^(page-1) - start
	hi := (start+uintptr(len(b)))&^(page-1) - start
	if hi <= lo {
		return false
	}
	if runtime.GOOS == "linux" {
		if _, _, errno := syscall.Syscall(syscall.SYS_MADVISE, start+lo, hi-lo, syscall.MADV_DONTNEED); errno != 0 {
			return false
		}
	} else {
		_, _, errno := syscall.Syscall6(syscall.SYS_MMAP, start+lo, hi-lo, syscall.PROT_READ|syscall.PROT_WRITE,
			syscall.MAP_PRIVATE|syscall.MAP_ANON|syscall.MAP_FIXED, ^uintptr(0), 0)
		if errno != 0 {
			return false
		}
	}
	clear(b[:lo])
	clear(b[hi:])
	return true
}
