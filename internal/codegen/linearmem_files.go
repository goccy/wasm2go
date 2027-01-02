package codegen

import (
	_ "embed"
	"fmt"
	"strings"

	"github.com/goccy/wasm2go/internal/wasm"
)

// The linear-memory allocation runtime ships as whole files, like the SIMD
// set: the guarded reservation needs system calls that the syscall package
// has only on linux and darwin (Mmap with Mprotect) and on windows
// (VirtualAlloc, through its DLL), so the implementation is split by build
// tag rather than name-filtered out of helpers.go. Its functions keep their
// lowercase names in both layouts — only the helpers.go helpers that call
// them (initLinearMemory, memoryGrow) are referenced across packages.

//go:embed helpers/linearmem_guard.go
var linearMemGuardSrc string

//go:embed helpers/linearmem_posix.go
var linearMemPosixSrc string

//go:embed helpers/linearmem_windows.go
var linearMemWindowsSrc string

//go:embed helpers/linearmem_heap.go
var linearMemHeapSrc string

//go:embed helpers/linearmem_norace.go
var linearMemNoRaceSrc string

//go:embed helpers/linearmem_race.go
var linearMemRaceSrc string

//go:embed helpers/linearmem_mmap.go
var linearMemMmapSrc string

//go:embed helpers/linearmem_other.go
var linearMemOtherSrc string

// linearMemBigEndianSrc keeps the output from building for a big-endian CPU: the
// code reads and writes the linear memory, which is little-endian, in the byte
// order of the CPU, so it would compute wrong values there. The constraint names
// all big-endian CPUs that Go has ports to. The undefined name is there to be
// read in the compiler's error.
const linearMemBigEndianSrc = `//go:build mips || mips64 || ppc64 || s390x

package helpers

var _ = a_big_endian_CPU_would_read_the_wasm_memory_wrongly
`

// appendLinearMemoryFiles adds the allocation runtime to the output tree of
// a module with linear memory, next to the Module struct (base/ in
// multi-package output).
func (t *translator) appendLinearMemoryFiles(files map[string][]byte) error {
	if len(t.mod.MemorySpace()) == 0 {
		return nil
	}
	dir, pkg := "", t.opts.Package
	if t.multiPackage {
		dir, pkg = "base/", "base"
	}
	for name, src := range map[string]string{
		"linearmem_guard.go":     linearMemGuardSrc,
		"linearmem_posix.go":     linearMemPosixSrc,
		"linearmem_windows.go":   linearMemWindowsSrc,
		"linearmem_norace.go":    linearMemNoRaceSrc,
		"linearmem_race.go":      linearMemRaceSrc,
		"linearmem_heap.go":      linearMemHeapSrc,
		"linearmem_mmap.go":      linearMemMmapSrc,
		"linearmem_other.go":     linearMemOtherSrc,
		"linearmem_bigendian.go": linearMemBigEndianSrc,
		"linearmem_limit.go":     t.linearMemoryLimitFile(pkg),
	} {
		content, err := runtimeSource([]byte(strings.Replace(src, "package helpers", "package "+pkg, 1)))
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		files[dir+name] = content
	}
	return nil
}

// linearMemoryLimitFile is the source of the generated package's
// linearmem_limit.go: the bounds of the linear memory's reservation, which
// the allocation runtime and memory.grow read (the helpers package has
// stand-ins for them, linearmem_limit_stub.go). In multi-package output the
// function bodies of the other packages test guardedLinearMemory through an
// exported name: the root package as it reaches every helper (helperRef),
// a package of function bodies through a constant of its own that equals
// it (guardedRef).
func (t *translator) linearMemoryLimitFile(pkg string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "package %s\n\n", pkg)
	b.WriteString("// The bounds of the linear memory's reservation (see linearmem_guard.go).\n")
	b.WriteString("const (\n")
	b.WriteString("\t// linearMemoryLimit is the most bytes the linear memory may grow to.\n")
	fmt.Fprintf(&b, "\tlinearMemoryLimit uint64 = %d\n", t.linearMemoryLimit())
	b.WriteString("\t// linearMemoryGuard is how far the reservation runs past the limit.\n")
	fmt.Fprintf(&b, "\tlinearMemoryGuard uint64 = %d\n", uint64(linearMemoryGuardBytes))
	b.WriteString("\t// linearMemoryInstanceLimit reports whether each instance's memory has a\n")
	b.WriteString("\t// limit of its own, its maxMem, and a reservation only that long plus the guard.\n")
	fmt.Fprintf(&b, "\tlinearMemoryInstanceLimit = %t\n", t.memInstanceLimit())
	b.WriteString(")\n")
	if t.multiPackage {
		b.WriteString("\n// GuardedLinearMemory is guardedLinearMemory for the module's other packages.\n")
		b.WriteString("const GuardedLinearMemory = guardedLinearMemory\n")
	}
	return b.String()
}

// linearMemoryGuardBytes is how far a linear memory's reservation runs past
// its limit (the most the memory may grow to): as far as a u32 static
// offset plus the widest plain access can reach. A wasm32 access (a u32
// address plus a u32 offset, computed without wrapping) then always lands
// inside the reservation, and so does a memory64 one whose address is
// below the limit and whose offset plus width is at most this much.
const linearMemoryGuardBytes = 1<<32 + 1<<16

// memReserveMax64 is the largest limit a memory64 reservation may have:
// half the 48-bit address space the 64-bit hosts give a process (Linux
// and macOS on amd64 and arm64 give it 2^47 bytes, which this would fill;
// a request the host cannot place fails when it is mapped).
const memReserveMax64 = 1 << 47

// memory64DefaultMax is the limit of a memory64 memory without a
// reachableMax, unless Options.Memory64Max gives another: 4 GiB.
const memory64DefaultMax = 1 << 32

// linearMemoryLimit is the most bytes the module's linear memory may grow
// to, the limit of its reservation. A wasm32 memory's is 4 GiB, which its
// addresses cannot pass, so its accesses need no check. A memory64
// memory's is its declared maximum, or Options.Memory64Max
// (memory64DefaultMax) when it has no reachableMax; the generated code
// compares memory64 addresses with it as a constant.
// Translate has refused the modules whose limit is not usable
// (validateMemory64Limit).
func (t *translator) linearMemoryLimit() uint64 { return memory64Limit(t.mod, t.opts) }

// reachableMax reports whether a memory64 memory with the limits l declares a
// maximum of at most memReserveMax64. A maximum is only a bound, memory.grow
// may fail before it, so one that cannot be reached is like none.
func reachableMax(l wasm.Limits) bool { return l.HasMax && l.Max <= memReserveMax64>>16 }

// memInstanceLimit reports whether the module's memory64 accesses are
// compared with each instance's own limit, its maxMem, rather than with
// linearMemoryLimit (Options.Memory64InstanceLimit).
func (t *translator) memInstanceLimit() bool {
	return t.opts.Memory64InstanceLimit && t.mod.Memory64() && len(t.mod.MemorySpace()) > 0
}

// memory64Limit is linearMemoryLimit for mod translated with opts.
func memory64Limit(mod *wasm.Module, opts Options) uint64 {
	if !mod.Memory64() || len(mod.MemorySpace()) == 0 {
		return 1 << 32
	}
	switch l := mod.MemorySpace()[0].Limits; {
	case reachableMax(l):
		return l.Max * 65536
	case opts.Memory64Max != 0:
		return (opts.Memory64Max + 0xffff) &^ 0xffff
	}
	return memory64DefaultMax
}

// validateMemory64Limit reports why mod cannot be translated with opts: a
// Memory64Max past memReserveMax64, or a limit below the memory's declared
// minimum.
func validateMemory64Limit(mod *wasm.Module, opts Options) error {
	if !mod.Memory64() || len(mod.MemorySpace()) == 0 {
		return nil
	}
	l := mod.MemorySpace()[0].Limits
	if !reachableMax(l) && opts.Memory64Max > memReserveMax64 {
		return fmt.Errorf("wasm2go: Memory64Max %d is more than the %d bytes a reservation of address space may hold", opts.Memory64Max, uint64(memReserveMax64))
	}
	if limit := memory64Limit(mod, opts); l.Min > limit>>16 {
		return fmt.Errorf("wasm2go: the memory64 memory's minimum of %d pages exceeds its limit of %d bytes (Memory64Max, -memory64-max, sets the limit of a memory that declares no maximum, or one that cannot be reached)", l.Min, limit)
	}
	return nil
}
