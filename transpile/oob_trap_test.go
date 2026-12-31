package transpile_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/simdfuse"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// TestOutOfBoundsAccessTraps runs a translated module whose loads and stores
// leave its linear memory — past memory.size, at u32-wrapped addresses, and at
// the furthest constant address plus static offset — and requires each one to
// end in the wasm out-of-bounds trap with the process still alive: as an error
// from an Inv_* entry point and as a panic from a direct export. It covers
// both ways an instance gets its memory: the constructor's own allocation and
// a copy-on-write snapshot mapping.
func TestOutOfBoundsAccessTraps(t *testing.T) {
	runOOBPrograms(t, "cg_oob.wasm", oobMain, []int{0, 1, 2, 4}, false, `inbounds ok 0
pastsize trap
wrapped trap
store trap
constoff trap
grow ok 1
grown ok 0
direct trap
snap-inbounds ok 0
snap-pastceiling trap
snap-wrapped trap
done`)
}

// TestAddressPlusOffsetPast4GiBTraps: the sum of an address and the static
// offset of an access does not wrap at 2^32, while the address itself does.
func TestAddressPlusOffsetPast4GiBTraps(t *testing.T) {
	loads := 0
	for _, tree := range translateFused(t, "cg_oob_sum.wasm", transpile.Options{}).FusedSimd {
		for _, n := range tree.Nodes {
			if simdfuse.ScalarMemOp(n.Op) {
				loads++
			}
		}
	}
	// The load at the constant address stays outside.
	if loads != 4 {
		t.Errorf("%d scalar loads are in fused regions, want 4", loads)
	}
	runOOBPrograms(t, "cg_oob_sum.wasm", oobSumMain, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}, false, `load 1 false
load past 0 true
large offset 0 false
large offset past 0 true
store 7 false
store past 0 true
atomic 1 false
atomic past 0 true
atomic add 0 false
atomic add past 0 true
wrapped address 2 false
wrapped address past 0 true
vector load 7 false
vector load past 0 true
vector store 3 false
vector store past 0 true
lane 1 false
lane past 0 true
fused load 12 false
fused load past 0 true
fused wrapped address 16 false
fused wrapped address past 0 true
fused index 16 false
fused index past 0 true
fused constant address 0 true`)
}

const oobSumMain = `package main

import (
	"errors"
	"fmt"

	$IMPORTS
)
` + oobTrapFunc + `
func main() {
	m := pkg.New()
	for _, c := range []struct {
		name string
		f    func(*$MOD, int32, int32) (int64, error)
		addr int32
	}{
		{"load", pkg.Inv_1_0, 0},
		{"load past", pkg.Inv_1_0, -8},
		{"large offset", pkg.Inv_1_1, 0},
		{"large offset past", pkg.Inv_1_1, -65536},
		{"store", pkg.Inv_1_2, 0},
		{"store past", pkg.Inv_1_2, -8},
		{"atomic", pkg.Inv_1_3, 0},
		{"atomic past", pkg.Inv_1_3, -8},
		{"atomic add", pkg.Inv_1_4, 0},
		{"atomic add past", pkg.Inv_1_4, -8},
		{"wrapped address", pkg.Inv_1_5, 8 - 70000},
		{"wrapped address past", pkg.Inv_1_5, -4 - 70000},
		{"vector load", pkg.Inv_1_6, 0},
		{"vector load past", pkg.Inv_1_6, -16},
		{"vector store", pkg.Inv_1_7, 0},
		{"vector store past", pkg.Inv_1_7, -16},
		{"lane", pkg.Inv_1_8, 0},
		{"lane past", pkg.Inv_1_8, -8},
		{"fused load", pkg.Inv_1_9, 0},
		{"fused load past", pkg.Inv_1_9, -96},
		{"fused wrapped address", pkg.Inv_1_10, 12 - 112},
		{"fused wrapped address past", pkg.Inv_1_10, -65536 - 112},
		{"fused index", pkg.Inv_1_11, 0},
		{"fused index past", pkg.Inv_1_11, -8},
		{"fused constant address", pkg.Inv_1_12, 0},
	} {
		v, err := c.f(m, c.addr, 0)
		fmt.Println(c.name, v, isOOBTrap(err))
	}
}
`

// TestOutOfBoundsStartSectionTraps requires a start section's out-of-bounds
// access to reach the constructor's caller as the wasm trap.
func TestOutOfBoundsStartSectionTraps(t *testing.T) {
	runOOBPrograms(t, "cg_oob_start.wasm", oobStartMain, []int{0}, false, "new trap")
}

// runOOBPrograms translates the fixture with both backends into both output
// layouts, runs mainSrc against each, and compares the output with want. The
// gcasm builds must carry an asm body for each function index in fns: with
// direct, one the direct-asm path emitted (and no pure build runs);
// otherwise one the listing transform made.
func runOOBPrograms(t *testing.T, fixture, mainSrc string, fns []int, direct bool, want string) {
	if runtime.GOOS == "js" || runtime.GOOS == "wasip1" {
		t.Skip("linear memories are not confined in WebAssembly")
	}
	if runtime.GOOS == "windows" {
		// It has no snapshots, with which the programs end.
		want, _, _ = strings.Cut(want, "\nsnap-")
	}
	bin := testfixture.Wasm(t, fixture)
	for _, multi := range []bool{false, true} {
		for _, pure := range []bool{false, true} {
			if pure && direct {
				continue
			}
			name := "single"
			format := "fn%d"
			if multi {
				name, format = "multi", "Fn%d"
			}
			if pure {
				name += "/pure"
			} else {
				name += "/gcasm"
			}
			t.Run(name, func(t *testing.T) {
				var names, directNames []string
				for _, fn := range fns {
					names = append(names, fmt.Sprintf(format, fn))
				}
				if direct {
					directNames = names
				}
				dir := buildOOBProgram(t, bin, multi, pure, mainSrc, directNames)
				t.Parallel()
				if !pure {
					requireAsmBodies(t, dir, names, direct)
				}
				for level, out := range goRunAtCPULevels(t, dir) {
					if got := strings.TrimSpace(out); got != want {
						t.Errorf("%s: got\n%s\nwant\n%s", level, got, want)
					}
				}
			})
		}
	}
}

// requireAsmBodies requires the asm files under dir to hold a body for each
// of names on both arches: a direct-asm one with direct, a transformed one
// otherwise.
func requireAsmBodies(t *testing.T, dir string, names []string, direct bool) {
	t.Helper()
	var asm strings.Builder
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".h" {
			return err
		}
		data, err := os.ReadFile(path)
		asm.Write(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		marker := "TEXT ·" + name + "(SB)"
		if direct {
			marker = "// direct-asm: " + name + "\n"
		}
		if got := strings.Count(asm.String(), marker); got != 2 {
			t.Errorf("%q appears %d times in the asm, want 2 (both arches)", marker, got)
		}
	}
}

// buildOOBProgram translates bin, with direct as Options.DirectAsmFuncs, and
// writes it with mainSrc as a runnable program. A hook file exports the
// helpers' out-of-bounds trap value as OOBTrap.
func buildOOBProgram(t *testing.T, bin []byte, multi, pure bool, mainSrc string, direct []string) string {
	t.Helper()
	if multi {
		defer transpile.SetMultiPackageThreshold(0)()
	}
	m, err := transpile.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	res, err := transpile.Translate(&buf, m, transpile.Options{
		Package:          "pkg",
		OutputImportPath: "oobtest/pkg",
		BulkExportPrefix: "w_",
		PureOnly:         pure,
		DirectAsmFuncs:   direct,
		// The memory64 fixture declares no maximum: its limit is raised
		// past a wasm32 reservation, so that its image's ceiling can be
		// longer than one. A wasm32 module is unaffected.
		Memory64Max: 16 << 30,
	})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	requireAmd64Baseline(t, res.Files)
	dir := t.TempDir()
	write := func(rel string, data []byte) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", []byte("module oobtest\n\ngo 1.25.0\n"))
	if buf.Len() > 0 {
		write("pkg/gen.go", buf.Bytes())
	}
	for _, set := range []map[string][]byte{res.Files, res.Sidecars, res.AuxFiles} {
		for name, data := range set {
			if len(data) > 0 {
				write("pkg/"+name, data)
			}
		}
	}

	// The layouts differ only in where the runtime lives: single-package
	// output has methods and the shared-image API on pkg; multi-package
	// output has free functions in pkg and the Module and shared-image API
	// in pkg/base.
	r := strings.NewReplacer(
		"$IMPORTS", `"oobtest/pkg"`,
		"$MOD", "pkg.Module",
		"$RT", "pkg",
		"$LOADAT", "m.LoadAt(0x7ffffff0)",
	)
	hook := "pkg/oobtrap_hook.go"
	if multi {
		hook = "pkg/base/oobtrap_hook.go"
		r = strings.NewReplacer(
			"$IMPORTS", "\"oobtest/pkg\"\n\t\"oobtest/pkg/base\"",
			"$MOD", "base.Module",
			"$RT", "base",
			"$LOADAT", "pkg.LoadAt(m, 0x7ffffff0)",
		)
	}
	write(hook, []byte("package "+filepath.Base(filepath.Dir(hook))+"\n\nvar OOBTrap error = memoryOutOfBounds{}\n"))
	write("main.go", []byte(r.Replace(mainSrc)))
	return dir
}

// oobTrapFunc is shared by the main programs: isOOBTrap reports whether r, an
// Inv_* error or a recovered panic value, is the out-of-bounds trap.
const oobTrapFunc = `
func isOOBTrap(r any) bool {
	err, ok := r.(error)
	return ok && errors.Is(err, $RT.OOBTrap)
}
`

const oobMain = `package main

import (
	"errors"
	"fmt"

	$IMPORTS
)

type invoke func(m *$MOD, l0, l1 int32) (int64, error)

func try(label string, m *$MOD, f invoke, l0 int32) {
	v, err := f(m, l0, 0)
	switch {
	case err == nil:
		fmt.Println(label, "ok", v)
	case isOOBTrap(err):
		fmt.Println(label, "trap")
	default:
		fmt.Println(label, "error", err)
	}
}

func direct(m *$MOD) {
	defer func() {
		if r := recover(); r != nil {
			if isOOBTrap(r) {
				fmt.Println("direct trap")
			} else {
				fmt.Println("direct panic", r)
			}
		}
	}()
	fmt.Println("direct ok", $LOADAT)
}
` + oobTrapFunc + `
func main() {
	m := pkg.New()
	try("inbounds", m, pkg.Inv_1_0, 0)
	try("pastsize", m, pkg.Inv_1_0, 65536)
	try("wrapped", m, pkg.Inv_1_0, -16)
	try("store", m, pkg.Inv_1_1, 65536)
	try("constoff", m, pkg.Inv_1_2, 0)
	try("grow", m, pkg.Inv_1_3, 1)
	try("grown", m, pkg.Inv_1_0, 65536)
	direct(m)

	img := $RT.NewSharedSnapshot(func() (*$MOD, error) { return pkg.New(), nil })
	if err := img.Err(); errors.Is(err, errors.ErrUnsupported) {
		return
	} else if err != nil {
		panic(err)
	}
	mem, err := img.Memory(2 * 65536)
	if err != nil {
		panic(err)
	}
	s := pkg.NewFromSnapshot(mem, img.Size(), img.Globals())
	try("snap-inbounds", s, pkg.Inv_1_0, 0)
	try("snap-pastceiling", s, pkg.Inv_1_0, 2*65536)
	try("snap-wrapped", s, pkg.Inv_1_0, -16)
	$RT.UnmapMemory(mem)
	fmt.Println("done")
}
`

const oobStartMain = `package main

import (
	"errors"
	"fmt"

	$IMPORTS
)
` + oobTrapFunc + `
func main() {
	defer func() {
		if r := recover(); r != nil {
			if isOOBTrap(r) {
				fmt.Println("new trap")
			} else {
				fmt.Println("new panic", r)
			}
		}
	}()
	_ = pkg.New()
	fmt.Println("new ok")
}

var _ = $RT.UnmapMemory
`

// TestMemory64OutOfBoundsAccessTraps is TestOutOfBoundsAccessTraps for a
// memory64 module: loads, stores, atomics and constant addresses past
// memory.size, past 4 GiB and near 2^64 — where the address plus offset or
// width wraps — all trap, through Inv_* entry points and a direct export,
// with the constructor's memory and with a copy-on-write snapshot whose
// ceiling is longer than a wasm32 reservation (Memory64Max raises the
// limit of the module, which declares no maximum, to 16 GiB), before and
// after it grows to that ceiling. memory.size bounds every access.
func TestMemory64OutOfBoundsAccessTraps(t *testing.T) {
	runOOBPrograms(t, "cg_oob64.wasm", oob64Main, []int{0, 1, 2, 4, 5, 6}, false, oob64Want)
}

const oob64Want = `inbounds ok 0
pastsize trap
high trap
top trap
store trap
offset-wrap trap
atomic trap
constoff trap
grow ok 1
grown ok 0
grown-past trap
direct trap
snap-data ok 6451055
snap-pastsize trap
snap-top trap
snap-grow ok 1
snap-grown-top ok 0
snap-pastceiling trap
done`

// TestMemory64DirectAsmOutOfBoundsTraps runs TestMemory64OutOfBoundsAccessTraps
// with the loads and stores emitted by the direct-asm path, whose bounds
// checks branch to the bundle's bounds trap.
func TestMemory64DirectAsmOutOfBoundsTraps(t *testing.T) {
	runOOBPrograms(t, "cg_oob64.wasm", oob64Main, []int{0, 1, 2, 5, 6}, true, oob64Want)
}

const oob64Main = `package main

import (
	"errors"
	"fmt"

	$IMPORTS
)

type invoke func(m *$MOD, l0, l1 int64) (int64, error)

func try(label string, m *$MOD, f invoke, addr uint64) {
	v, err := f(m, int64(addr), 0)
	switch {
	case err == nil:
		fmt.Println(label, "ok", v)
	case isOOBTrap(err):
		fmt.Println(label, "trap")
	default:
		fmt.Println(label, "error", err)
	}
}

func direct(m *$MOD) {
	defer func() {
		if r := recover(); r != nil {
			if isOOBTrap(r) {
				fmt.Println("direct trap")
			} else {
				fmt.Println("direct panic", r)
			}
		}
	}()
	fmt.Println("direct ok", $LOADAT)
}
` + oobTrapFunc + `
func main() {
	m := pkg.New()
	try("inbounds", m, pkg.Inv_1_0, 65536-8)
	try("pastsize", m, pkg.Inv_1_0, 65536-7)
	try("high", m, pkg.Inv_1_0, 1<<32)
	try("top", m, pkg.Inv_1_0, 1<<64-8)
	try("store", m, pkg.Inv_1_1, 65536-4)
	try("offset-wrap", m, pkg.Inv_1_2, 1<<64-16)
	try("atomic", m, pkg.Inv_1_4, 65536-2)
	try("constoff", m, pkg.Inv_1_5, 0)
	try("grow", m, pkg.Inv_1_3, 1)
	try("grown", m, pkg.Inv_1_0, 2*65536-8)
	try("grown-past", m, pkg.Inv_1_0, 2*65536-7)
	direct(m)

	img := $RT.NewSharedSnapshot(func() (*$MOD, error) { return pkg.New(), nil })
	if err := img.Err(); errors.Is(err, errors.ErrUnsupported) {
		return
	} else if err != nil {
		panic(err)
	}
	// The smallest ceiling longer than a wasm32 reservation.
	const ceiling = 8<<30 + 64<<10 + 65536
	mem, err := img.Memory(ceiling)
	if err != nil {
		panic(err)
	}
	s := pkg.NewFromSnapshot(mem, img.Size(), img.Globals())
	try("snap-data", s, pkg.Inv_1_0, 1024)
	try("snap-pastsize", s, pkg.Inv_1_0, 65536-7)
	try("snap-top", s, pkg.Inv_1_0, ceiling-8)
	try("snap-grow", s, pkg.Inv_1_3, ceiling/65536-1)
	try("snap-grown-top", s, pkg.Inv_1_0, ceiling-8)
	try("snap-pastceiling", s, pkg.Inv_1_0, ceiling-7)
	$RT.UnmapMemory(mem)
	fmt.Println("done")
}
`
