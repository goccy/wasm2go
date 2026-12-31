package transpile_test

import (
	"runtime"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/transpile"
)

// pageAboveSrc is Go source for the programs that put a readable page
// right where a reservation ends. A host places a new mapping above the
// last ones (darwin) or below them (Linux): below them, the address past
// a new reservation is that of a mapping made before. makeRoom frees size
// bytes of address space under a page of the program's own, the plug, so
// that a reservation of size bytes made next ends at the plug on such a
// host, and readablePageAt makes the page at end readable: the plug, or a
// page mapped at end where nothing is.
//
// The page is not always there: the Go runtime maps memory of its own at
// any time (its heap, its threads' stacks), and one of its mappings may
// take the room before the reservation does, or the place past it. An
// access past the reservation must trap whatever is there, so the programs
// make the same accesses either way: with the page there, an access that
// were let through would read it, and with something else or nothing
// there, it would read that or end the program with a fault outside the
// reservation; either is not the trap the test asks for.
const pageAboveSrc = `
func makeRoom(size uintptr) uintptr {
	page := uintptr(syscall.Getpagesize())
	hole, _, errno := syscall.Syscall6(syscall.SYS_MMAP, 0, size+2*page, syscall.PROT_NONE, syscall.MAP_PRIVATE|syscall.MAP_ANON, ^uintptr(0), 0)
	if errno != 0 {
		panic(errno)
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_MUNMAP, hole, size+page, 0); errno != 0 {
		panic(errno)
	}
	return hole + size + page
}

func readablePageAt(end, plug uintptr) bool {
	page := uintptr(syscall.Getpagesize())
	if end == plug {
		_, _, errno := syscall.Syscall(syscall.SYS_MPROTECT, plug, page, syscall.PROT_READ|syscall.PROT_WRITE)
		return errno == 0
	}
	at, _, errno := syscall.Syscall6(syscall.SYS_MMAP, end, page, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON, ^uintptr(0), 0)
	return errno == 0 && at == end
}

// mapped says whether the page at addr is mapped, with any protection:
// msync fails with ENOMEM on a page that is not.
func mapped(addr uintptr) bool {
	_, _, errno := syscall.Syscall(syscall.SYS_MSYNC, addr, uintptr(syscall.Getpagesize()), syscall.MS_ASYNC)
	return errno != syscall.ENOMEM
}
`

// TestMem64InstanceLimit pins Options.Memory64InstanceLimit on a module
// whose limit is 64 GiB: an instance on a memory of 1 MiB grows to 1 MiB
// and no further, traps at its own limit, and an access that would land
// past its reservation, which ends 1 MiB plus the guard into the address
// space, traps instead of reaching a page mapped there: at a run-time
// address, at a constant one, and with a static offset past the guard. The
// module's limit alone would let those accesses through. An empty memory
// handed in cannot grow. Both backends.
func TestMem64InstanceLimit(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" || !strings.HasSuffix(runtime.GOARCH, "64") {
		t.Skip("the program maps pages next to the reservation as 64-bit linux and darwin do")
	}
	for _, tc := range []struct {
		name string
		opts transpile.Options
	}{
		{name: "asm", opts: transpile.Options{Memory64Max: 64 << 30, Memory64InstanceLimit: true}},
		{name: "pure", opts: transpile.Options{Memory64Max: 64 << 30, Memory64InstanceLimit: true, PureOnly: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runMem64(t, buildMem64Main(t, "cg_mem64_instance_limit.wat", `package main

import (
	"fmt"
	"syscall"
	"unsafe"

	"m64test/pkg"
)

const (
	limit = 1 << 20
	guard = 1<<32 + 1<<16
)

func main() {
	plug := makeRoom(limit + guard)
	mem, err := pkg.MapMemory(limit)
	if err != nil {
		panic(err)
	}
	m := pkg.NewWithMemory(mem, pkg.InitialMemoryBytes)
	run := func(label string, f func() any) {
		defer func() {
			if r := recover(); r != nil {
				fmt.Printf("%s: trap %v\n", label, r)
			}
		}()
		fmt.Printf("%s: %v\n", label, f())
	}
	run("grow 15", func() any { return m.Grow(15) })
	run("grow 1", func() any { return m.Grow(1) })
	run("load8 limit-1", func() any { return m.Load8(limit - 1) })
	run("load8 limit", func() any { return m.Load8(limit) })
	// A readable page right where the instance's reservation ends, where
	// it can be put (pageAboveSrc).
	end := uintptr(unsafe.Pointer(unsafe.SliceData(mem))) + limit + guard
	if readablePageAt(end, plug) {
		*(*byte)(unsafe.Pointer(end)) = 0x5a
	}
	run("load8 past the reservation", func() any { return m.Load8(limit + guard) })
	run("load8 at a constant past the reservation", func() any { return m.Load8Const() })
	run("load8 with an offset past the guard", func() any { return m.Load8Far(limit) })
	// An empty memory handed in is a limit of 0: it cannot grow.
	e := pkg.NewWithMemory(nil, 0)
	run("empty grow 1", func() any { return e.Grow(1) })
	run("empty load8 0", func() any { return e.Load8(0) })
}
`+pageAboveSrc, tc.opts))
			want := strings.Join([]string{
				"grow 15: 1",
				"grow 1: -1",
				"load8 limit-1: 0",
				"load8 limit: trap wasm: memory access out of bounds",
				"load8 past the reservation: trap wasm: memory access out of bounds",
				"load8 at a constant past the reservation: trap wasm: memory access out of bounds",
				"load8 with an offset past the guard: trap wasm: memory access out of bounds",
				"empty grow 1: -1",
				"empty load8 0: trap wasm: memory access out of bounds",
			}, "\n")
			if got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// TestMem64InstanceLimitFromReserve pins where NewWithWASIReserve takes an
// instance's limit from under Options.Memory64InstanceLimit: reserveBytes,
// whose instance grows that far and no further and reserves only that
// much plus the guard; and 0, NewWithWASI's, whose instance has the
// module's limit.
func TestMem64InstanceLimitFromReserve(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" || !strings.HasSuffix(runtime.GOARCH, "64") {
		t.Skip("the program maps pages next to the reservation as 64-bit linux and darwin do")
	}
	got := runMem64(t, buildMem64Main(t, "cg_mem64_instance_limit_wasi.wat", `package main

import (
	"fmt"
	"syscall"
	"unsafe"

	"m64test/pkg"
)

const (
	limit = 1 << 20
	guard = 1<<32 + 1<<16
)

func main() {
	run := func(label string, f func() any) {
		defer func() {
			if r := recover(); r != nil {
				fmt.Printf("%s: trap %v\n", label, r)
			}
		}()
		fmt.Printf("%s: %v\n", label, f())
	}
	wasi := pkg.NewWASI(pkg.HostWASIConfig())
	m := pkg.NewWithWASIReserve(wasi, limit)
	run("grow 15", func() any { return m.Grow(15) })
	run("grow 1", func() any { return m.Grow(1) })
	run("load8 limit", func() any { return m.Load8(limit) })
	// The reservation ends at the limit and the guard: the page there is
	// not mapped, or, if a mapping of another's is there, it stays once
	// the instance's memory is given back.
	end := uintptr(unsafe.Pointer(unsafe.SliceData(m.Memory()))) + limit + guard
	endsThere := !mapped(end)
	if !endsThere {
		m.ReleaseMemory()
		endsThere = mapped(end)
	}
	fmt.Println("the reservation ends at the limit and the guard:", endsThere)
	d := pkg.NewWithWASI(pkg.NewWASI(pkg.HostWASIConfig()))
	run("default grow 32", func() any { return d.Grow(32) })
}
`+pageAboveSrc, transpile.Options{Memory64Max: 64 << 30, Memory64InstanceLimit: true}))
	want := strings.Join([]string{
		"grow 15: 1",
		"grow 1: -1",
		"load8 limit: trap wasm: memory access out of bounds",
		"the reservation ends at the limit and the guard: true",
		"default grow 32: 1",
	}, "\n")
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// TestMem64InstanceLimitOfALongerMemory pins that a memory handed in that
// is longer than the module's limit is a limit of the module's under
// Options.Memory64InstanceLimit: the runtime copies it into a reservation
// of that limit plus the guard, and no access gets past that reservation.
func TestMem64InstanceLimitOfALongerMemory(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" || !strings.HasSuffix(runtime.GOARCH, "64") {
		t.Skip("the program maps pages next to the reservation as 64-bit linux and darwin do")
	}
	for _, tc := range []struct {
		name string
		opts transpile.Options
	}{
		{name: "asm", opts: transpile.Options{Memory64Max: 1 << 20, Memory64InstanceLimit: true}},
		{name: "pure", opts: transpile.Options{Memory64Max: 1 << 20, Memory64InstanceLimit: true, PureOnly: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runMem64(t, buildMem64Main(t, "cg_mem64_instance_limit.wat", `package main

import (
	"fmt"
	"syscall"
	"unsafe"

	"m64test/pkg"
)

const (
	limit = 1 << 20
	guard = 1<<32 + 1<<16
)

func main() {
	run := func(label string, f func() any) {
		defer func() {
			if r := recover(); r != nil {
				fmt.Printf("%s: trap %v\n", label, r)
			}
		}()
		fmt.Printf("%s: %v\n", label, f())
	}
	longer := make([]byte, 2*limit)
	plug := makeRoom(limit + guard)
	m := pkg.NewWithMemory(longer, pkg.InitialMemoryBytes)
	run("grow 15", func() any { return m.Grow(15) })
	run("grow 1", func() any { return m.Grow(1) })
	run("load8 limit", func() any { return m.Load8(limit) })
	// A readable page right where the reservation ends, where it can be
	// put (pageAboveSrc).
	end := uintptr(unsafe.Pointer(unsafe.SliceData(m.Memory()))) + limit + guard
	if readablePageAt(end, plug) {
		*(*byte)(unsafe.Pointer(end)) = 0x5a
	}
	run("load8 with an offset past the guard", func() any { return m.Load8Far(limit) })
}
`+pageAboveSrc, tc.opts))
			want := strings.Join([]string{
				"grow 15: 1",
				"grow 1: -1",
				"load8 limit: trap wasm: memory access out of bounds",
				"load8 with an offset past the guard: trap wasm: memory access out of bounds",
			}, "\n")
			if got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// TestMem64InstanceLimitOfAForkChild pins that a fork child has its
// parent's limit from the start under Options.Memory64InstanceLimit, for a
// parent of its own memory, which CopyForker copies into one only as long
// as the guest's memory, and for a parent on MapMemory, which it duplicates
// with ForkMemory: the child grows to the parent's limit, in a reservation
// of that limit plus the guard, so no access reaches past what it
// reserved.
func TestMem64InstanceLimitOfAForkChild(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" || !strings.HasSuffix(runtime.GOARCH, "64") {
		t.Skip("the program maps pages next to the reservation as 64-bit linux and darwin do")
	}
	got := runMem64(t, buildMem64Main(t, "cg_mem64_instance_limit_fork.wat", `package main

import (
	"fmt"
	"syscall"
	"unsafe"

	"m64test/pkg"
)

const (
	limit = 1 << 20
	guard = 1<<32 + 1<<16
)

type forker struct{}

func (forker) Fork(parent *pkg.Module, child *pkg.WasiStubs, pid int32) (*pkg.Module, func(int32), error) {
	c, done, err := pkg.CopyForker.Fork(parent, child, pid)
	if err != nil {
		return c, done, err
	}
	run := func(label string, f func() any) {
		defer func() {
			if r := recover(); r != nil {
				fmt.Printf("%s: trap %v\n", label, r)
			}
		}()
		fmt.Printf("%s: %v\n", label, f())
	}
	// Past the copy and a guard, still inside the child's reservation.
	base := uintptr(unsafe.Pointer(unsafe.SliceData(c.Memory())))
	end := base + uintptr(len(c.Memory())) + guard
	page := uintptr(syscall.Getpagesize())
	at, _, errno := syscall.Syscall6(syscall.SYS_MMAP, end, page, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON, ^uintptr(0), 0)
	fmt.Println("a page fits past the copy and a guard:", errno == 0 && at == end)
	run("child load8 past the copy and a guard", func() any { return c.Load8Far(int64(len(c.Memory())) + guard - 1<<32) })
	run("child grow 15", func() any { return c.Grow(15) })
	run("child grow 1", func() any { return c.Grow(1) })
	return c, done, err
}

func main() {
	cfg := pkg.HostWASIConfig()
	cfg.Fork = forker{}
	fmt.Println("parent of its own memory")
	m := pkg.NewWithWASI(pkg.NewWASI(cfg))
	fmt.Println("parent run:", m.Run())
	// A parent on a mapping of the runtime's forks through ForkMemory.
	fmt.Println("parent on MapMemory")
	mem, err := pkg.MapMemory(limit)
	if err != nil {
		panic(err)
	}
	pkg.InstallDataSegments(mem)
	mm := pkg.NewWithMemory(pkg.NewWASI(cfg), mem, pkg.InitialMemoryBytes)
	fmt.Println("parent run:", mm.Run())
}
`, transpile.Options{Memory64Max: 1 << 20, Memory64InstanceLimit: true}))
	child := []string{
		"a page fits past the copy and a guard: false",
		"child load8 past the copy and a guard: trap wasm: memory access out of bounds",
		"child grow 15: 1",
		"child grow 1: -1",
		"parent run: 0",
	}
	want := strings.Join(append(append([]string{"parent of its own memory"}, child...), append([]string{"parent on MapMemory"}, child...)...), "\n")
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}
