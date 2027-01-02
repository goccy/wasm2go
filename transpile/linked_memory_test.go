package transpile_test

import (
	"bytes"
	"math/bits"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// requireOfLinkedModules requires the output want of the program src with two
// modules, pkg and other, whose exports are all entry exports, in each layout.
// The names of src are those of several packages, where pkgbase and otherbase
// are the packages of the Modules. With opts.PureOnly there is no assembly in
// any layout.
func requireOfLinkedModules(t *testing.T, pkg, other []byte, src, want string, opts transpile.Options) {
	t.Helper()
	for _, bin := range [][]byte{pkg, other} {
		m, err := transpile.Parse(bytes.NewReader(bin))
		if err != nil {
			t.Fatal(err)
		}
		for _, exp := range m.Exports {
			opts.EntryExports = append(opts.EntryExports, exp.Name)
		}
	}
	// The exports are methods in the single-package output.
	single := strings.NewReplacer(
		"\tpkgbase \"m64test/pkg/base\"\n", "", "pkgbase.", "pkg.", "pkg.New", "pkg.New", "pkg.Inv_", "pkg.Inv_", "pkg.", "(*pkg.Module).",
		"\totherbase \"m64test/other/base\"\n", "", "otherbase.", "other.", "other.New", "other.New", "other.Dylink", "other.Dylink", "other.", "(*other.Module).",
	).Replace(src)
	for _, l := range layouts {
		for _, pure := range []bool{true, false} {
			name := l.name + "/pure"
			if !pure {
				if opts.PureOnly {
					continue
				}
				name = l.name + "/asm"
			}
			t.Run(name, func(t *testing.T) {
				src := src
				if l.module == "pkg" {
					src = single
				}
				t.Parallel()
				opts := codegen.WithMultiPackageThreshold(opts, l.packageBytes)
				opts.PureOnly = pure
				dir := buildMem64Bin(t, pkg, src, opts)
				addTranslated(t, dir, "other", other, opts)
				if l.module == "pkg" { // several packages export it
					host := []byte("package other\n\nvar AccessMemory = accessMemory\n")
					if err := os.WriteFile(filepath.Join(dir, "other", "host.go"), host, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if got := runMem64(t, dir); got != want {
					t.Fatalf("got:\n%s\nwant:\n%s", got, want)
				}
			})
		}
	}
}

// Instances of two modules have one memory: each sees what the others write,
// and how the memory grows, whichever grows it. The results are those of
// another WebAssembly runtime.
func TestLinkedMemory(t *testing.T) {
	const pkg = `(module
  (memory (export "mem") 1 5)
  (data (i32.const 10) "\00\01\02\03\04\05\06\07\08\09")
  (func (export "load") (param i32) (result i32) (i32.load8_u (local.get 0)))
  (func (export "store") (param i32 i32) (i32.store8 (local.get 0) (local.get 1)))
  (func (export "size") (result i32) (memory.size))
  (func (export "grow") (param i32) (result i32) (memory.grow (local.get 0))))`
	// The bytes between its first data segments are others'. The last one is over
	// the first.
	const other = `(module
  (import "wasi_snapshot_preview1" "environ_sizes_get" (func $sizes (param i32 i32) (result i32)))
  (import "env" "mem" (memory 1 8))
  (import "env" "base" (global $base i32))
  (import "env" "grow" (func $grow (param i32) (result i32)))
  (export "again" (memory 0))
  (global $start (mut i32) (i32.const 0))
  (start $begin)
  (func $begin (global.set $start (i32.load8_u (i32.const 16))))
  (data (i32.const 12) "\a0")
  (data (i32.const 16) "\a1")
  (data (i32.const 65538) "\a2")
  (data (i32.const 14) "\a3")
  (data (global.get $base) "\a4")
  (func (export "start") (result i32) (global.get $start))
  (func (export "load") (param i32) (result i32) (i32.load8_u (local.get 0)))
  (func (export "size") (result i32) (memory.size))
  (func (export "grow") (param i32) (result i32) (memory.grow (local.get 0)))
  (func (export "fill") (param i32 i32 i32) (memory.fill (local.get 0) (local.get 1) (local.get 2)))
  (func (export "sizes") (param i32)
    (drop (call $sizes (local.get 0) (i32.add (local.get 0) (i32.const 4)))))
  (func (export "growAndStore") (param $v i32) (result i32)
    (local $at i32)
    (i32.store8 (i32.const 20) (local.get $v))
    (local.set $at (i32.mul (call $grow (i32.const 1)) (i32.const 65536)))
    (i32.store8 (local.get $at) (i32.add (i32.load8_u (i32.const 20)) (i32.const 1)))
    (i32.load8_u (local.get $at))))`
	const src = `package main

import (
	"fmt"
	"runtime"

	"m64test/other"
	otherbase "m64test/other/base"
	"m64test/pkg"
	pkgbase "m64test/pkg/base"
)

type env struct{ grow func(n int32) int32 }

func (e env) Grow(m *otherbase.Module, n int32) int32 { return e.grow(n) }
func (env) Base(*otherbase.Module) int32              { return 12 }

func try(f func()) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Println("trap:", r)
		}
	}()
	f()
}

func main() {
	a := pkg.New()
	link := func() *otherbase.Module {
		return other.NewWithLinkedMemory(otherbase.NewWASI(otherbase.WASIConfig{}), env{func(n int32) int32 { return pkg.Grow(a, n) }}, pkg.LinkedMemory(a))
	}

	// The segment that the memory is too short for: the ones before it stay.
	try(func() { link() })
	fmt.Println(pkg.Load(a, 11), pkg.Load(a, 12), pkg.Load(a, 13), pkg.Load(a, 14), pkg.Load(a, 15), pkg.Load(a, 16))

	fmt.Println(pkg.Grow(a, 1))
	pkg.Store(a, 16, 7)
	b, c := link(), link()
	fmt.Println(other.Start(b), other.Load(b, 11), pkg.Load(a, 12), pkg.Load(a, 14), pkg.Load(a, 65538), pkg.Load(a, 65539), pkg.Load(a, 17))
	// The memory does not grow, and so move, while the host has it.
	otherbase.AccessMemory(b, func([]byte) { fmt.Println(pkg.LinkedMemory(a).Mu.TryLock()) })
	pkg.Store(a, 65539, 5)
	fmt.Println(other.Load(b, 65539), other.Load(c, 65539), other.Size(b), len(other.Memory(c)))

	fmt.Println(other.GrowAndStore(b, 40), pkg.Load(a, 2*65536), other.Load(c, 2*65536), pkg.Load(a, 20))
	fmt.Println(other.Grow(c, 1), pkg.Size(a), other.Size(b), other.Size(c), len(pkg.Memory(a)))
	other.Fill(b, 4*65536-1, 9, 1)
	fmt.Println(pkg.Load(a, 4*65536-1), other.Load(c, 4*65536-1))
	try(func() { other.Fill(b, 4*65536-1, 9, 2) })
	fmt.Println(other.GrowMemory(b, 1), other.Grow(b, 1), pkg.Size(a), other.Size(c))

	pkg.Store(a, 100, 1)
	pkg.Store(a, 104, 1)
	other.Sizes(b, 100)
	fmt.Println(pkg.Load(a, 100), pkg.Load(a, 104))

	// Another instance has the memory from the one that has it from the first.
	fmt.Println(other.LinkedMemory(b) == pkg.LinkedMemory(a))

	// Instances that nothing else has are gone; the memory stays for the last.
	for range 10 {
		link()
	}
	collect := func() {
		runtime.GC()
		runtime.GC()
	}
	collect()
	pkg.Grow(a, 0)
	fmt.Println(len(pkg.LinkedMemory(a).Views))
	runtime.KeepAlive(b)
	runtime.KeepAlive(c)
	b, link = nil, nil
	keep := linked(pkg.New())
	collect()
	fmt.Println(other.Load(keep, 10), other.Grow(keep, 1), other.Load(keep, 65538))

	// Only the instance whose memory it is can release it.
	other.ReleaseMemory(c)
	fmt.Println(pkg.Load(a, 65538))
	pkg.ReleaseMemory(a)
	fmt.Println(len(other.Memory(c)) == len(pkg.Memory(a)))

	// Without the memory of another, the module has one of its own, with the data
	// that the host has put there and what only the constructor can place.
	own := other.NewWithMemory(nil, env{}, make([]byte, 2*65536), 2*65536)
	fmt.Println(other.Grow(own, 0), other.Load(own, 12), other.Load(own, 14))
	try(func() { other.NewWithMemory(nil, env{}, make([]byte, 65536), 65536) })
	try(func() { other.NewWithLinkedMemory(nil, env{}, nil) })
}

func linked(m *pkgbase.Module) *otherbase.Module {
	pkg.Grow(m, 1)
	return other.NewWithLinkedMemory(otherbase.NewWASI(otherbase.WASIConfig{}), env{}, pkg.LinkedMemory(m))
}
`
	requireOfLinkedModules(t, testfixture.WasmOf(t, pkg), testfixture.WasmOf(t, other), src, `trap: wasm: memory access out of bounds
1 160 3 4 5 161
1
161 1 164 163 162 0 7
false
5 5 2 131072
41 41 41 40
3 4 4 4 262144
9 9
trap: wasm: memory access out of bounds
4 -1 5 5
0 0
true
2
0 2 162
162
true
2 164 0
trap: wasm: memory access out of bounds
trap: runtime error: invalid memory address or nil pointer dereference`, transpile.Options{})
}

// Each data segment makes as much Go code in a module that imports its memory as
// in one with a memory of its own.
func TestCodeOfDataSegmentsOfALinkedMemory(t *testing.T) {
	t.Parallel()
	codeSize := func(memory string, segments int) int {
		wat := `(module (import "env" "base" (global $base i32)) ` + memory +
			strings.Repeat(`(data (i32.const 8) "active") (data "passive")`, segments) +
			strings.Repeat(`(data (global.get $base) "placed by the host")`, segments) + `)`
		dir := t.TempDir()
		addTranslated(t, dir, "pkg", testfixture.WasmOf(t, wat), transpile.Options{PureOnly: true})
		files, err := filepath.Glob(filepath.Join(dir, "pkg", "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		size := 0
		for _, f := range files {
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			size += len(src)
		}
		return size
	}
	growth := func(memory string) int { return codeSize(memory, 200) - codeSize(memory, 100) }
	own, imported := growth(`(memory 1)`), growth(`(import "env" "mem" (memory 1))`)
	if own != imported {
		t.Errorf("300 data segments make %d bytes of Go code, and with an imported memory %d", own, imported)
	}
}

// The constructor writes nothing into the memory of others if the elements,
// which come first, do not fit their table.
func TestElementsBeforeDataOfALinkedMemory(t *testing.T) {
	pkg := testfixture.WasmOf(t, `(module (memory (export "mem") 1) (func (export "load") (param i32) (result i32) (i32.load8_u (local.get 0))))`)
	other := testfixture.WasmOf(t, `(module
  (import "env" "mem" (memory 1))
  (import "env" "at" (global $at i32))
  (table 2 funcref)
  (elem (global.get $at) func $f)
  (data (i32.const 10) "\07")
  (func $f (export "f")))`)
	const src = `package main

import (
	"fmt"

	"m64test/other"
	otherbase "m64test/other/base"
	"m64test/pkg"
)

type env struct{ at int32 }

func (e env) At(*otherbase.Module) int32 { return e.at }

func try(f func()) {
	defer func() { fmt.Println(recover()) }()
	f()
}

func main() {
	m := pkg.New()
	for _, at := range []int32{2, 1} {
		try(func() { other.F(other.NewWithLinkedMemory(env{at}, pkg.LinkedMemory(m))) })
		fmt.Println(pkg.Load(m, 10))
	}
}
`
	// The constructor is the same Go code with assembly.
	opts := transpile.Options{PureOnly: true}
	requireOfLinkedModules(t, pkg, other, src, "wasm: table access out of bounds\n0\n<nil>\n7", opts)
}

// A module that starts threads has a memory of its own, with no way to give it
// to others or to take theirs: each thread has a copy of the instance.
func TestThreadsHaveNoLinkedMemory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	addTranslated(t, dir, "pkg", testfixture.WasmOf(t, `(module
  (import "wasi" "thread-spawn" (func $spawn (param i32) (result i32)))
  (import "env" "mem" (memory 1))
  (export "mem" (memory 0))
  (func (export "wasi_thread_start") (param i32 i32) (drop (memory.grow (i32.const 1))))
  (func (export "f") (drop (call $spawn (i32.const 0)))))`), transpile.Options{PureOnly: true, EntryExports: []string{"mem", "f", "wasi_thread_start"}})
	files, err := filepath.Glob(filepath.Join(dir, "pkg", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("%d files: %v", len(files), err)
	}
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), "LinkedMemory") {
			t.Errorf("%s links the memory", filepath.Base(f))
		}
	}
}

// The memory is within the limits that the importing module declares, and as
// long as the reservation that its code relies on.
func TestLimitsOfALinkedMemory(t *testing.T) {
	const src = `package main

import (
	"fmt"

	"m64test/other"
	otherbase "m64test/other/base"
	"m64test/pkg"
	pkgbase "m64test/pkg/base"
)

type env struct{}

func link(m *pkgbase.Module) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Println(r)
		}
	}()
	b := other.NewWithLinkedMemory(env{}, pkg.LinkedMemory(m))
	fmt.Println(other.Size(b), other.Load(b, 0))
}

var _ *otherbase.Module

func main() {
	m := pkg.New()
	link(m)
	pkg.GrowMemory(m, 1)
	pkg.Memory(m)[0] = 7
	link(m)
	link(pkg.NewWithMemory(make([]byte, 11*65536), 2*65536))
	link(pkg.NewWithMemory(make([]byte, 10*65536+1), 2*65536)) // it grows to 10 pages
}
`
	const memory = `wasm2go: import "env" "mem": the memory `
	const small = memory + `has less than 131072 bytes, which the module declares`
	const large = memory + `can have more than 655360 bytes, the module's limit`
	const large32 = memory + `can have more than 4294836224 bytes, the module's limit`
	const short = memory + `can only have less than 655360 bytes, the module's limit, which needs -memory64-instance-limit`
	const all = memory + `has less than 4294967296 bytes, which the module declares`
	lower := short + "\n" + short + "\n" + short + "\n" + short
	if bits.UintSize == 32 { // the code relies on no reservation
		lower = small + "\n2 7\n2 0\n2 0"
	}
	for _, c := range []struct {
		name, exported, imported string
		opts                     transpile.Options
		want                     string
	}{
		{name: "32", exported: "1 5", imported: "2 10", want: small + "\n2 7\n" + large + "\n2 0"},
		{name: "32 without a maximum", exported: "1", imported: "2", want: small + "\n2 7\n2 0\n2 0"},
		{name: "32 above what a memory may grow to", exported: "65535", imported: "2", want: large32 + "\n" + large32 + "\n2 0\n2 0"},
		{name: "32 of all pages", exported: "65536", imported: "65536", want: "65536 0\n65536 7\n" + all + "\n" + all},
		{name: "64 of the same maximum", exported: "i64 1 10", imported: "i64 2 10", want: small + "\n2 7\n2 0\n2 0"},
		{name: "64 of a lower maximum", exported: "i64 1 5", imported: "i64 2 10", want: lower},
		{name: "64 of a lower maximum with instance limits", exported: "i64 1 5", imported: "i64 2 10",
			opts: transpile.Options{Memory64InstanceLimit: true}, want: small + "\n2 7\n2 0\n2 0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if bits.UintSize == 32 && (c.exported == "65535" || c.exported == "65536") {
				t.Skip("the host has no such memory")
			}
			addr := "i32"
			if strings.HasPrefix(c.exported, "i64") {
				addr = "i64"
			}
			pkg := testfixture.WasmOf(t, `(module (memory (export "mem") `+c.exported+`) (func (export "size") (result `+addr+`) (memory.size)))`)
			other := testfixture.WasmOf(t, `(module (import "env" "mem" (memory `+c.imported+`))
  (func (export "size") (result `+addr+`) (memory.size))
  (func (export "load") (param `+addr+`) (result i32) (i32.load (local.get 0))))`)
			c.opts.PureOnly = true // the constructors are the same Go code
			requireOfLinkedModules(t, pkg, other, src, c.want, c.opts)
		})
	}
}
