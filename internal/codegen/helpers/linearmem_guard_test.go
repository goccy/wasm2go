//go:build (linux || darwin || windows) && !386 && !arm && !mips && !mipsle

package helpers

import (
	"sync"
	"sync/atomic"
	"testing"
	"unsafe"
)

const page = 65536

// readSink keeps faultAt's load from being optimized away.
var readSink byte

// faultAt reads m's linear-memory base + off with faults turned into panics,
// as the generated entry points arm them, and returns what memoryAccessTrap
// made of the recovered value (nil when the read succeeded).
func faultAt(m *Module, off uint64) (got any) {
	defer setPanicOnFault(setPanicOnFault(true))
	defer func() {
		if r := recover(); r != nil {
			got = memoryAccessTrap(m, r)
		}
	}()
	readSink = *(*byte)(unsafe.Add(m.M, uintptr(off)))
	return nil
}

func newReservedModule(t *testing.T, minBytes uint64) *Module {
	t.Helper()
	m := &Module{memMu: &sync.Mutex{}, memSize: &atomic.Uint64{}, threads: &threadPool{}}
	m.memory = initLinearMemory(m, minBytes, minBytes*2)
	m.M = unsafe.Pointer(unsafe.SliceData(m.memory))
	m.memSize.Store(minBytes)
	m.maxMem = 1 << 32
	return m
}

// newSharedModule returns a module with a shared memory of one page that may grow
// to ceiling bytes.
func newSharedModule(ceiling uint64) *Module {
	m := &Module{maxMem: ceiling, memMu: &sync.Mutex{}, memSize: &atomic.Uint64{}, threads: &threadPool{}, memShared: true}
	m.memory = initLinearMemory(m, page, ceiling)
	m.M = unsafe.Pointer(unsafe.SliceData(m.memory))
	m.memSize.Store(page)
	return m
}

func TestNewLinearMemoryIsGuarded(t *testing.T) {
	m := newReservedModule(t, page)
	if got, want := uint64(len(m.memReserve)), linearMemoryReserve; got != want {
		t.Fatalf("reservation is %d bytes, want %d", got, want)
	}
	if len(m.memory) != page || cap(m.memory) != page {
		t.Fatalf("memory len/cap = %d/%d, want %d/%d", len(m.memory), cap(m.memory), page, page)
	}
	m.memory[page-1] = 1
	if got := faultAt(m, page-1); got != nil {
		t.Fatalf("in-bounds read faulted: %v", got)
	}
	for _, off := range []uint64{page, 1 << 32, linearMemoryReserve - 1} {
		if got := faultAt(m, off); got != (memoryOutOfBounds{}) {
			t.Fatalf("read at %#x: got %v, want the out-of-bounds trap", off, got)
		}
	}
}

func TestMemoryGrowReservedInPlace(t *testing.T) {
	m := newReservedModule(t, page)
	base := m.M
	if prev := memoryGrow(m, 2); prev != 1 {
		t.Fatalf("memoryGrow returned %d, want 1", prev)
	}
	if m.M != base {
		t.Fatal("growing a reserved memory moved it")
	}
	if len(m.memory) != 3*page || cap(m.memory) != 3*page {
		t.Fatalf("memory len/cap = %d/%d, want %d", len(m.memory), cap(m.memory), 3*page)
	}
	if m.memory[3*page-1] != 0 {
		t.Fatal("a freshly grown page is not zero")
	}
	m.memory[3*page-1] = 1
	if got := faultAt(m, 3*page); got != (memoryOutOfBounds{}) {
		t.Fatalf("read past the grown size: got %v, want the out-of-bounds trap", got)
	}
	m.maxMem = 3 * page
	if prev := memoryGrow(m, 1); prev != -1 {
		t.Fatalf("growing past maxMem returned %d, want -1", prev)
	}
}

func TestMemoryAccessTrapPassesOtherValues(t *testing.T) {
	m := newReservedModule(t, page)
	if got := memoryAccessTrap(m, "wasm: unreachable"); got != "wasm: unreachable" {
		t.Fatalf("a non-fault value changed: %v", got)
	}
	// A fault outside the reservation is the host's own bug: it must not be
	// reported as a guest trap.
	foreign := hostFault(uintptr(m.M) - 1)
	defer func() {
		if r := recover(); r != foreign {
			t.Fatalf("recovered %v, want the foreign fault re-raised", r)
		}
	}()
	memoryAccessTrap(m, foreign)
	t.Fatal("memoryAccessTrap returned for a fault outside the reservation")
}

type hostFault uintptr

func (f hostFault) Addr() uintptr { return uintptr(f) }

func TestEmptyLinearMemory(t *testing.T) {
	m := newReservedModule(t, 0)
	if len(m.memory) != 0 {
		t.Fatalf("memory len = %d, want 0", len(m.memory))
	}
	if got := faultAt(m, 0); got != (memoryOutOfBounds{}) {
		t.Fatalf("read of an empty memory: got %v, want the out-of-bounds trap", got)
	}
	if prev := memoryGrow(m, 1); prev != 0 {
		t.Fatalf("memoryGrow returned %d, want 0", prev)
	}
	m.memory[0] = 1
}

// A caller-supplied memory that outgrows its capacity moves into a guarded
// reservation instead of a heap array, and grows in place from then on.
func TestMemoryGrowRelocatesIntoReservation(t *testing.T) {
	m := newTestModule(make([]byte, page))
	m.M = unsafe.Pointer(unsafe.SliceData(m.memory))
	m.memory[page-1] = 7
	if prev := memoryGrow(m, 1); prev != 1 {
		t.Fatalf("memoryGrow returned %d, want 1", prev)
	}
	if m.memReserve == nil {
		t.Fatal("the relocated memory has no reservation")
	}
	if m.memory[page-1] != 7 {
		t.Fatal("relocation lost the old contents")
	}
	if got := faultAt(m, 2*page); got != (memoryOutOfBounds{}) {
		t.Fatalf("read past the relocated memory: got %v, want the out-of-bounds trap", got)
	}
	base := m.M
	if prev := memoryGrow(m, 1); prev != 2 || m.M != base {
		t.Fatalf("second grow: prev=%d moved=%v, want 2 in place", prev, m.M != base)
	}
}

// A shared memory's ceiling past the memory's limit is cut to it.
func TestSharedMemoryClampsToAddressSpace(t *testing.T) {
	m := newSharedModule(16 << 30)
	if len(m.memory) != 1<<32 {
		t.Fatalf("memory len = %d, want %d", len(m.memory), uint64(1)<<32)
	}
}

func TestReleaseLinearMemory(t *testing.T) {
	_, reserve, err := newLinearMemory(page, linearMemoryLimit)
	if err != nil {
		t.Fatal(err)
	}
	releaseLinearMemory(reserve)
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("releasing an already released reservation did not panic")
		}
	}()
	releaseLinearMemory(reserve)
}

// adoptedModule builds a Module on memory, memSize bytes of which are the
// guest's, as a constructor does.
func adoptedModule(memory []byte, memSize uint64, shared bool) *Module {
	m := &Module{maxMem: 1 << 32, memMu: &sync.Mutex{}, memSize: &atomic.Uint64{}, threads: &threadPool{}, memShared: shared}
	m.memory = adoptCallerMemory(m, memory, memSize)
	m.M = unsafe.Pointer(unsafe.SliceData(m.memory))
	m.memSize.Store(memSize)
	return m
}

// Heap memory handed to a constructor is copied into a reservation of the
// instance's own, which ends at memory.size.
func TestAdoptCallerMemoryCopiesHeapMemory(t *testing.T) {
	heap := make([]byte, 2*page)
	heap[page-1] = 7
	m := adoptedModule(heap, page, false)
	if unsafe.SliceData(m.memory) == unsafe.SliceData(heap) || m.memReserve == nil {
		t.Fatal("heap memory was taken in place")
	}
	if len(m.memory) != page || m.memory[page-1] != 7 {
		t.Fatalf("memory len = %d, last byte %d, want %d and 7", len(m.memory), m.memory[page-1], page)
	}
	if got := faultAt(m, page); got != (memoryOutOfBounds{}) {
		t.Fatalf("read past memory.size: got %v, want the out-of-bounds trap", got)
	}
}

// handedMemory returns a memory of two pages for a constructor to take.
func handedMemory(t *testing.T) []byte {
	t.Helper()
	mem, _, err := newLinearMemory(2*page, linearMemoryLimit)
	if err != nil {
		t.Fatal(err)
	}
	return mem
}

func TestAdoptCallerMemoryTakesMemoryInPlace(t *testing.T) {
	mem := handedMemory(t)
	mem[page] = 9
	takenInPlace(t, mem)
}

// takenInPlace requires that a mapping of two pages, the second of which
// begins with a 9, is taken in place and closed past memory.size;
// memory.grow opens it again as far as the mapping reaches, and past that
// moves the memory, as a file mapping has no file under the rest of its
// reservation. It releases the mapping when the test ends.
func takenInPlace(t *testing.T, mem []byte) {
	t.Helper()
	t.Cleanup(func() {
		if err := unmapLinearMemory(mem); err != nil {
			t.Error(err)
		}
	})
	m := adoptedModule(mem, page, false)
	if m.M != unsafe.Pointer(unsafe.SliceData(mem)) {
		t.Fatal("the mapping was not taken in place")
	}
	if got := faultAt(m, page); got != (memoryOutOfBounds{}) {
		t.Fatalf("read past memory.size: got %v, want the out-of-bounds trap", got)
	}
	if prev := memoryGrow(m, 1); prev != 1 || m.M != unsafe.Pointer(unsafe.SliceData(mem)) {
		t.Fatalf("grow within the mapping: prev=%d moved=%v, want 1 in place", prev, m.M != unsafe.Pointer(unsafe.SliceData(mem)))
	}
	if got := faultAt(m, page); got != nil || m.memory[page] != 9 {
		t.Fatalf("the reopened page: fault %v, byte %d, want 9", got, m.memory[page])
	}
	if prev := memoryGrow(m, 1); prev != 2 || m.M == unsafe.Pointer(unsafe.SliceData(mem)) {
		t.Fatalf("grow past the mapping: prev=%d, want 2 in a memory of its own", prev)
	}
	m.memory[3*page-1] = 1
	if m.memory[page] != 9 {
		t.Fatal("moving the memory lost its contents")
	}
	if got := faultAt(m, 3*page); got != (memoryOutOfBounds{}) {
		t.Fatalf("read past the moved memory: got %v, want the out-of-bounds trap", got)
	}
}

// A shared memory's slice spans its ceiling from the start, but only its size is
// accessible. An instance that joins it takes the same memory, and when one
// grows it, the other reaches the new pages, too.
func TestSharedMemoryGrowsForAllAgents(t *testing.T) {
	m := newSharedModule(4 * page)
	joined := adoptedModule(m.memory, page, true)
	joined.maxMem = m.maxMem
	joinAgentState(joined, m.memMu, m.memSize, m.threads)
	if joined.M != m.M || len(joined.memory) != 4*page || len(m.memory) != 4*page {
		t.Fatalf("memories of %d and %d bytes, the same: %v; want one of %d", len(m.memory), len(joined.memory), joined.M == m.M, 4*page)
	}
	for size, grown := range []*Module{1: m, 2: joined, 3: m} {
		if grown == nil {
			continue
		}
		end := uint64(size) * page
		for _, agent := range []*Module{m, joined} {
			if got := faultAt(agent, end-1); got != nil {
				t.Fatalf("read below the size of %#x: %v", end, got)
			}
			for _, off := range []uint64{end, 4*page - 1} {
				if got := faultAt(agent, off); got != (memoryOutOfBounds{}) {
					t.Fatalf("read at %#x with a size of %#x: got %v, want the out-of-bounds trap", off, end, got)
				}
			}
		}
		if prev := memoryGrow(grown, 1); prev != int32(size) {
			t.Fatalf("memoryGrow returned %d, want %d", prev, size)
		}
	}
	if prev := memoryGrow(joined, 1); prev != -1 {
		t.Fatalf("growing past the ceiling returned %d, want -1", prev)
	}
	if got := faultAt(m, 4*page-1); got != nil {
		t.Fatalf("read of the last byte: %v", got)
	}
}

// Heap memory handed to a constructor as a shared one is copied into a
// reservation, too, and spans the memory handed in.
func TestAdoptCallerMemoryCopiesSharedHeapMemory(t *testing.T) {
	heap := make([]byte, 2*page)
	heap[page-1] = 7
	m := adoptedModule(heap, page, true)
	if len(m.memory) != 2*page || m.memory[page-1] != 7 {
		t.Fatalf("memory len = %d, last byte %d, want %d and 7", len(m.memory), m.memory[page-1], 2*page)
	}
	if got := faultAt(m, page); got != (memoryOutOfBounds{}) {
		t.Fatalf("read past memory.size: got %v, want the out-of-bounds trap", got)
	}
	if prev := memoryGrow(m, 1); prev != 1 || faultAt(m, 2*page-1) != nil {
		t.Fatalf("memoryGrow returned %d, want 1 and the page open", prev)
	}
}

// The mapping handed in for a shared memory is taken as it is: it may be that of
// an instance whose agents have grown it past the size given.
func TestAdoptCallerMemoryKeepsSharedMapping(t *testing.T) {
	mem := handedMemory(t)
	defer releaseLinearMemory(mem)
	m := adoptedModule(mem, page, true)
	if len(m.memory) != 2*page || m.M != unsafe.Pointer(unsafe.SliceData(mem)) {
		t.Fatal("the shared memory's mapping was not taken as it is")
	}
	if got := faultAt(m, page); got != nil {
		t.Fatalf("read of the mapping past memory.size: %v", got)
	}
}

func TestUnmapLinearMemory(t *testing.T) {
	mem := handedMemory(t)
	if err := unmapLinearMemory(mem); err != nil {
		t.Fatal(err)
	}
	if err := unmapLinearMemory(mem); err == nil {
		t.Fatal("unmapping an unmapped memory succeeded")
	}
}

// releaseMemory gives the runtime's reservation back at once, and only
// once; the instance is left without a memory.
func TestReleaseMemoryGivesTheReservationBack(t *testing.T) {
	m := newReservedModule(t, page)
	reserve := m.memReserve
	releaseMemory(m)
	if m.memory != nil || m.memReserve != nil || m.M != nil || m.memSize.Load() != 0 {
		t.Fatal("the released instance still has a memory")
	}
	if err := unmapLinearMemory(reserve); err == nil {
		t.Fatal("the reservation was still mapped after releaseMemory")
	}
	releaseMemory(m) // nothing left to give back
}

// A memory the constructor was handed is its caller's: releaseMemory
// leaves it mapped.
func TestReleaseMemoryLeavesAHandedMapping(t *testing.T) {
	mem := handedMemory(t)
	m := adoptedModule(mem, page, false)
	releaseMemory(m)
	if m.M == nil {
		t.Fatal("releaseMemory took the caller's memory from the instance")
	}
	if err := unmapLinearMemory(mem); err != nil {
		t.Fatalf("the caller's mapping was released: %v", err)
	}
}
