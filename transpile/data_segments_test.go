package transpile_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// Where active data segments overlap, the later one is what the memory holds,
// wherever it starts.
func TestOverlappingDataSegments(t *testing.T) {
	t.Parallel()
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

func main() {
	var m *base.Module = pkg.New()
	fmt.Printf("%x %x\n", pkg.Load(m, 8), pkg.Load(m, 100))
	mem := make([]byte, pkg.InitialMemoryBytes)
	pkg.InstallDataSegments(mem)
	fmt.Println(string(mem[8:16]), string(mem[100:108]))
}
`
	requireOfEachLayout(t, testfixture.WasmOf(t, `(module (memory 1)
		(data (i32.const 100) "last one")
		(data (i32.const 10) "aaaaaa")
		(data (i32.const 8) "bbbb")
		(data (i32.const 9) "c")
		(func (export "load") (param i32) (result i64) (i64.load (local.get 0))))`),
		src, "6161616162626362 656e6f207473616c\nbcbbaaaa last one")
}

// The constructor copies the data segments whose place the host gives, a few or
// many of them, one after the other, and drops them. It leaves the passive ones.
func TestDataSegmentsAtAnImportedGlobal(t *testing.T) {
	t.Parallel()
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

type env struct{}

func (env) At(*base.Module) int32 { return 8 }

func main() {
	m := pkg.New(env{})
	pkg.Passive(m)
	fmt.Printf("%x %x ", pkg.Load(m, 0), pkg.Load(m, 8))
	defer func() { fmt.Print(recover()) }()
	pkg.Dropped(m)
}
`
	for n, want := range map[int]string{1: "61", 3: "636261", 4: "64636261", 6: "666564636261"} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			t.Parallel()
			var late strings.Builder
			for i := range n {
				fmt.Fprintf(&late, "(data $late%d (global.get $at) %q)", i, strings.Repeat(string(rune('a'+n-1-i)), n-i))
			}
			requireOfEachLayout(t, testfixture.WasmOf(t, `(module (import "env" "at" (global $at i32)) (memory 1)
				(data $passive "passive!") `+late.String()+`
				(func (export "passive") (memory.init $passive (i32.const 0) (i32.const 0) (i32.const 8)))
				(func (export "dropped") (memory.init $late0 (i32.const 0) (i32.const 0) (i32.const 1)))
				(func (export "load") (param i32) (result i64) (i64.load (local.get 0))))`),
				src, "2165766973736170 "+want+" wasm: memory access out of bounds")
		})
	}
}

// A shared image holds the data segments past 4 GiB too, whichever kind they
// are, and nothing after them.
func TestSharedImageOfDataPast4GiB(t *testing.T) {
	const src = `package main

import (
	"errors"
	"fmt"

	"m64test/pkg"
)

func main() {
	const size = pkg.InitialMemoryBytes
	img := pkg.NewSharedImageInPlace(size, func(mem []byte) (*pkg.Module, error) {
		pkg.InstallDataSegments(mem)
		m := pkg.NewWithMemory(mem, size)
		mem[1<<32+16] = 1
		return m, nil
	})
	if errors.Is(img.Err(), errors.ErrUnsupported) {
		fmt.Print("unsupported")
		return
	}
	mem, err := img.Memory(size)
	fmt.Printf("%v %d %q %q", err, img.DataEnd(), mem[8:12], mem[1<<32+4:1<<32+17])
}
`
	for name, module := range map[string]string{
		"active":  `(memory i64 65540 65540) (data (i64.const 0x100000004) "hello") (data (i64.const 8) "low")`,
		"passive": `(memory i64 65540 65540) (data $d "hello") (data (i64.const 8) "low") (func $s (memory.init $d (i64.const 0x100000004) (i32.const 0) (i32.const 5))) (start $s)`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := buildMem64Bin(t, testfixture.WasmOf(t, "(module "+module+")"), src, transpile.Options{PureOnly: true})
			got := runMem64(t, dir)
			if got == "unsupported" {
				t.Skip("no shared images on this platform")
			}
			if want := `<nil> 4294967295 "low\x00" "hello\x00\x00\x00\x00\x00\x00\x00\x00"`; got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// An active data segment is dropped once it is in the memory: memory.init finds
// nothing in it, and data.drop does nothing.
func TestActiveDataSegmentIsDropped(t *testing.T) {
	t.Parallel()
	const wat = `(module (memory %[1]s) (data $d (%[2]s.const 0) "abcd")
  (func (export "init") (param %[2]s i32 i32) (memory.init $d (local.get 0) (local.get 1) (local.get 2)))
  (func (export "drop") (data.drop $d)))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

func traps(f func()) (trap bool) {
	defer func() { trap = recover() != nil }()
	f()
	return false
}

func main() {
	m := pkg.New()
	fmt.Println(traps(func() { pkg.Init(m, 0, 0, 0) }), traps(func() { pkg.Init(m, 65536, 0, 0) }))
	fmt.Println(traps(func() { pkg.Init(m, 65537, 0, 0) }), traps(func() { pkg.Init(m, -1, 0, 0) }))
	fmt.Println(traps(func() { pkg.Init(m, 0, 1, 0) }), traps(func() { pkg.Init(m, 0, 0, 1) }))
	pkg.Drop(m)
	fmt.Println(traps(func() { pkg.Init(m, 0, 0, 0) }))
}
`
	const want = "false false\ntrue true\ntrue true\nfalse"
	for _, address := range []struct{ limits, typ string }{{"1", "i32"}, {"i64 1", "i64"}} {
		t.Run(address.typ, func(t *testing.T) {
			requireOfEachLayout(t, testfixture.WasmOf(t, fmt.Sprintf(wat, address.limits, address.typ)), src, want)
		})
	}
}

// A module without a memory can have data segments, which nothing can copy.
func TestDataSegmentsWithoutMemory(t *testing.T) {
	bin := testfixture.WasmOf(t, `(module (data $d "abcd") (func (export "drop") (result i32) (data.drop $d) (i32.const 1)))`)
	requireOfEachLayout(t, bin, `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() { fmt.Println(pkg.Drop(pkg.New())) }
`, "1")
}

// An active data segment that does not fit the memory traps, also if it is
// empty. A memory that is larger than the declared minimum can hold it: the
// constructor copies it there. A part of a page is no memory.
func TestDataSegmentOutOfBounds(t *testing.T) {
	t.Parallel()
	const src = `package main

import (
	"fmt"
	"runtime"

	"m64test/pkg"
)

func try(f func()) {
	defer func() { fmt.Println(recover()) }()
	f()
}

func main() {
	try(func() { pkg.New() })
	try(func() { pkg.InstallDataSegments(make([]byte, 65535)) })
	mem := make([]byte, 131072)
	pkg.InstallDataSegments(mem)
	fmt.Printf("%q\n", mem[65534:65539])
	try(func() { pkg.NewWithMemory(mem, 65537) })
	try(func() { pkg.NewWithMemory(mem, pkg.InitialMemoryBytes) })
	try(func() {
		m := pkg.NewWithMemory(mem, 131072)
		fmt.Printf("%q ", pkg.Memory(m)[65534:65539])
		runtime.KeepAlive(m)
	})
}
`
	const trap = "wasm: memory access out of bounds"
	// want is the output where New does initial, InstallDataSegments with a byte
	// less than a page does short and puts installed into two pages, and
	// NewWithMemory with two pages does two.
	want := func(initial, short, installed, two string) string {
		return fmt.Sprintf("%s\n%s\n%q\nwasm2go: memory size is no multiple of the page size (65536 bytes)\n%s\n%s",
			initial, short, installed, initial, two)
	}
	// Without a function, a module is always translated into one package.
	requireOfEachLayout(t, testfixture.WasmOf(t, `(module (memory 1) (data (i32.const 65535) "abc") (func (export "f")))`),
		src, want(trap, "<nil>", "\x00\x00\x00\x00\x00", `"\x00abc\x00" <nil>`))
	for name, tc := range map[string]struct{ module, want string }{
		"fits":             {`(memory 1) (data (i32.const 65533) "abc")`, want("<nil>", trap, "bc\x00\x00\x00", `"bc\x00\x00\x00" <nil>`)},
		"empty at the end": {`(memory 1) (data (i32.const 65535) "a") (data (i32.const 65536) "")`, want("<nil>", trap, "\x00a\x00\x00\x00", `"\x00a\x00\x00\x00" <nil>`)},
		"empty past it":    {`(memory 1) (data (i32.const 65535) "a") (data (i32.const 65537) "")`, want(trap, trap, "\x00a\x00\x00\x00", `"\x00a\x00\x00\x00" <nil>`)},
		"end of 4 GiB":     {`(memory 1) (data (i32.const 65534) "a") (data (i32.const -1) "bc")`, want(trap, "<nil>", "a\x00\x00\x00\x00", trap)},
		"end of 64 bits":   {`(memory i64 1) (data (i64.const 65534) "a") (data (i64.const -1) "bc")`, want(trap, "<nil>", "a\x00\x00\x00\x00", trap)},
		"one of two":       {`(memory 1) (data (i32.const 65534) "ab") (data (i32.const 65536) "c")`, want(trap, trap, "ab\x00\x00\x00", `"abc\x00\x00" <nil>`)},
		"no page":          {`(memory 0) (data (i32.const 65534) "ab")`, want(trap, "<nil>", "\x00\x00\x00\x00\x00", `"ab\x00\x00\x00" <nil>`)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			single := strings.ReplaceAll(src, "pkg.Memory(", "(*pkg.Module).Memory(")
			dir := buildMem64Bin(t, testfixture.WasmOf(t, "(module "+tc.module+")"), single, transpile.Options{PureOnly: true})
			if got := runMem64(t, dir); got != tc.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}
}
