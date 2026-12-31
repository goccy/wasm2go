//go:build linux || darwin || windows

package helpers

import (
	"errors"
	"fmt"
	"sync"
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
// that backs it, limit plus the guard long. It never moves and is readable
// and writable exactly up to its length: commitLinearMemory extends that in
// place as it grows, as far as limit.
func newLinearMemory(minBytes, limit uint64) (mem, reserve []byte, err error) {
	// A shared memory is allocated at its ceiling, which a caller may set
	// past the limit; nothing beyond the limit is reachable.
	minBytes = min(minBytes, limit)
	reserve, err = recordedMapping(func() ([]byte, error) { return reservePages(int(limit + linearMemoryGuard)) })
	if err != nil {
		return nil, nil, fmt.Errorf("reserving linear memory: %w", err)
	}
	if err := commitLinearMemory(reserve, 0, minBytes); err != nil {
		return nil, nil, errors.Join(err, unmapLinearMemory(reserve))
	}
	return reserve[:minBytes:minBytes], reserve, nil
}

// commitLinearMemory makes reserve[from:to] readable and writable. The pages
// read as zero, as freshly grown wasm memory must.
func commitLinearMemory(reserve []byte, from, to uint64) error {
	if from == to {
		return nil
	}
	if err := openPages(reserve[from:to]); err != nil {
		return fmt.Errorf("committing linear memory: %w", err)
	}
	return nil
}

// decommitLinearMemory makes reserve[from:to] inaccessible again, keeping
// what the pages hold: commitLinearMemory opens them as they were.
func decommitLinearMemory(reserve []byte, from, to uint64) error {
	if from >= to {
		return nil
	}
	if err := closePages(reserve[from:to]); err != nil {
		return fmt.Errorf("closing linear memory: %w", err)
	}
	return nil
}

// linearMappings records the length of every mapping recordedMapping made, by
// its base address: a release unmaps exactly that mapping, whatever length
// and capacity the slice it is handed has.
var linearMappings = struct {
	sync.Mutex
	length map[uintptr]int
}{length: map[uintptr]int{}}

// recordedMapping makes a mapping with mmap (placedMapping) and records it in
// linearMappings.
func recordedMapping(mmap func() ([]byte, error)) ([]byte, error) {
	mem, err := placedMapping(mmap)
	if err != nil {
		return nil, err
	}
	linearMappings.Lock()
	linearMappings.length[uintptr(unsafe.Pointer(unsafe.SliceData(mem)))] = len(mem)
	linearMappings.Unlock()
	return mem, nil
}

// linearMappingReservation returns the whole mapping mem starts, when
// recordedMapping made it: the reservation, which commitLinearMemory and
// decommitLinearMemory open and close page by page. A constructor takes such
// a memory in place: its pages past the memory fault, as the bounds of every
// access assume.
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

// releaseLinearMemory returns a linear memory from newLinearMemory or
// mapLinearMemory to the OS — the whole mapping, whatever length the slice
// has. Unmapping a mapping this package made can only fail on a slice that
// did not come from it, so a failure is a bug and panics.
func releaseLinearMemory(mem []byte) {
	if err := unmapLinearMemory(mem); err != nil {
		panic("wasm2go: " + err.Error())
	}
}

// unmapLinearMemory is releaseLinearMemory for a caller that reports the
// failure itself: it unmaps the mapping that starts at mem's base, as long as
// linearMappings recorded it.
func unmapLinearMemory(mem []byte) error {
	base := unsafe.SliceData(mem)
	linearMappings.Lock()
	length, ok := linearMappings.length[uintptr(unsafe.Pointer(base))]
	delete(linearMappings.length, uintptr(unsafe.Pointer(base)))
	linearMappings.Unlock()
	if !ok {
		return fmt.Errorf("releasing linear memory: %p is not the start of a linear memory mapping", base)
	}
	if err := unmapPages(unsafe.Slice(base, length)); err != nil {
		return fmt.Errorf("releasing linear memory: %w", err)
	}
	return nil
}
