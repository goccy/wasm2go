package transpile_test

import (
	"fmt"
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
		"active":  `(memory i64 65540) (data (i64.const 0x100000004) "hello") (data (i64.const 8) "low")`,
		"passive": `(memory i64 65540) (data $d "hello") (data (i64.const 8) "low") (func $s (memory.init $d (i64.const 0x100000004) (i32.const 0) (i32.const 5))) (start $s)`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := buildMem64Bin(t, testfixture.WasmOf(t, "(module "+module+")"), src, transpile.Options{PureOnly: true, Memory64Max: 8 << 30})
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
// empty. A memory that is larger than the declared minimum can hold it.
func TestDataSegmentOutOfBounds(t *testing.T) {
	t.Parallel()
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

func try(f func()) {
	defer func() { fmt.Println(recover()) }()
	f()
}

func main() {
	try(func() { pkg.New() })
	try(func() { pkg.InstallDataSegments(make([]byte, 65536)) })
	mem := make([]byte, 131072)
	try(func() { pkg.InstallDataSegments(mem) })
	fmt.Printf("%q\n", mem[65534:65539])
	try(func() { pkg.NewWithMemory(mem, pkg.InitialMemoryBytes) })
	try(func() { pkg.NewWithMemory(mem, 131072) })
}
`
	const trap = "wasm: memory access out of bounds"
	// want is the output where New does initial, and InstallDataSegments with
	// one page and with two and NewWithMemory with two pages do the others.
	want := func(initial, one, two, mem string) string {
		return fmt.Sprintf("%s\n%s\n%s\n%q\n%s\n%s", initial, one, two, mem, initial, two)
	}
	// Without a function, a module is always translated into one package.
	requireOfEachLayout(t, testfixture.WasmOf(t, `(module (memory 1) (data (i32.const 65535) "abc") (func (export "f")))`),
		src, want(trap, trap, "<nil>", "\x00abc\x00"))
	for name, tc := range map[string]struct{ module, want string }{
		"fits":             {`(memory 1) (data (i32.const 65533) "abc")`, want("<nil>", "<nil>", "<nil>", "bc\x00\x00\x00")},
		"empty at the end": {`(memory 1) (data (i32.const 65535) "a") (data (i32.const 65536) "")`, want("<nil>", "<nil>", "<nil>", "\x00a\x00\x00\x00")},
		"empty past it":    {`(memory 1) (data (i32.const 65535) "a") (data (i32.const 65537) "")`, want(trap, trap, "<nil>", "\x00a\x00\x00\x00")},
		"end of 4 GiB":     {`(memory 1) (data (i32.const 65534) "a") (data (i32.const -1) "bc")`, want(trap, trap, trap, "\x00\x00\x00\x00\x00")},
		"end of 64 bits":   {`(memory i64 1) (data (i64.const 65534) "a") (data (i64.const -1) "bc")`, want(trap, trap, trap, "\x00\x00\x00\x00\x00")},
		"one of two":       {`(memory 1) (data (i32.const 65534) "ab") (data (i32.const 65536) "c")`, want(trap, trap, "<nil>", "abc\x00\x00")},
		"no page":          {`(memory 0) (data (i32.const 65534) "ab")`, want(trap, "<nil>", "<nil>", "ab\x00\x00\x00")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := buildMem64Bin(t, testfixture.WasmOf(t, "(module "+tc.module+")"), src, transpile.Options{PureOnly: true})
			if got := runMem64(t, dir); got != tc.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}
}
