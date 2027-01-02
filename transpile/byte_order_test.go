package transpile_test

import (
	"fmt"
	"go/build"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// writeByteOrderProgram writes a program that prints what the loads of
// byte_order.wat return and the bytes that its stores and a signal write.
func writeByteOrderProgram(t *testing.T, multi bool) (dir string) {
	t.Helper()
	wasi := "prog/pkg"
	if multi {
		wasi = "prog/pkg/base"
	}
	dir, _ = writeProgram(t, testfixture.Wasm(t, "byte_order.wasm"), transpile.Options{}, multi, `package main

import (
	"fmt"

	"prog/pkg"
	wasi "`+wasi+`"
)

func main() {
	w := wasi.NewWASI(wasi.WASIConfig{})
	m := pkg.NewWithWASI(w)
	fmt.Println($CALL{Load16}(0))
	fmt.Println($CALL{Load32}(0))
	fmt.Println($CALL{Load64}(0))
	$CALL{Store}(0x01020304, 0x1112131415161718, 1.5, -2.5)
	for at := int32(32); at < 96; at++ {
		fmt.Printf("%02x", $CALL{Byte}(at))
		if at%8 == 7 {
			fmt.Println()
		}
	}
	fmt.Println("register:", $CALL{Register}())
	w.PostSignal(10) // SIGUSR1
	fmt.Println("raised:", $CALL{Byte}(16), $CALL{Byte}(17), $CALL{Byte}(18), $CALL{Byte}(19))
}
`)
	return dir
}

// TestMemoryIsLittleEndian requires the little-endian order of the bytes from
// every load and store of several bytes, and from the flag that a signal raises.
// CI runs it on a big-endian CPU, too.
func TestMemoryIsLittleEndian(t *testing.T) {
	t.Parallel()
	const want = `513 -32639 513 -32639
67305985 67305985 -2071756671 1.5399896e-36
578437695752307201 5.447603722011605e-270
0403020104030000
1817161514131211
1817161518170000
0000c03f00000000
00000000000004c0
feffffff00000000
feffffffffffffff
0000000000000000
register: 0
raised: 1 0 0 0
`
	requireOutput(t, writeByteOrderProgram(t, false), want)
	requireOutput(t, writeByteOrderProgram(t, true), want)
}

// writeAtomicByteOrderProgram writes a program that prints what the atomic loads
// and waits of a module return and the bytes that its atomic stores write, with
// the instructions that they are while the instance has one agent and then with
// those for several. addr is the type of an address of its memory.
func writeAtomicByteOrderProgram(t *testing.T, addr string, multi bool) (dir string) {
	t.Helper()
	memory := ""
	if addr == "i64" {
		memory = "i64"
	}
	base := "prog/pkg"
	if multi {
		base = "prog/pkg/base"
	}
	dir, _ = writeProgram(t, testfixture.WasmOf(t, strings.ReplaceAll(`(module
	  (memory (export "memory") `+memory+` 1 1 shared)
	  (data (ADDR.const 0) "\81\02\83\04\85\06\87\08")
	  (func (export "loads") (result i32 i32 i32 i32 i32 i32 i32 i64 i64 i64 i64 i64 i64 i64 i64)
	    (i32.atomic.load8_u (ADDR.const 0)) (i32.atomic.load8_u (ADDR.const 1))
	    (i32.atomic.load8_u (ADDR.const 2)) (i32.atomic.load8_u (ADDR.const 3))
	    (i32.atomic.load16_u (ADDR.const 0)) (i32.atomic.load16_u (ADDR.const 2))
	    (i32.atomic.load (ADDR.const 4))
	    (i64.atomic.load8_u (ADDR.const 4)) (i64.atomic.load8_u (ADDR.const 5))
	    (i64.atomic.load8_u (ADDR.const 6)) (i64.atomic.load8_u (ADDR.const 7))
	    (i64.atomic.load16_u (ADDR.const 4)) (i64.atomic.load16_u (ADDR.const 6))
	    (i64.atomic.load32_u (ADDR.const 4))
	    (i64.atomic.load (ADDR.const 0)))
	  (func (export "wait") (param i32 i64) (result i32 i32)
	    (memory.atomic.wait32 (ADDR.const 0) (local.get 0) (i64.const 0))
	    (memory.atomic.wait64 (ADDR.const 0) (local.get 1) (i64.const 0)))
	  (func (export "store") (param i32 i64)
	    (i64.store (ADDR.const 16) (i64.const -1)) ;; what the stores of a part leave
	    (i32.atomic.store8 (ADDR.const 17) (local.get 0))
	    (i32.atomic.store16 (ADDR.const 18) (local.get 0))
	    (i64.atomic.store8 (ADDR.const 20) (local.get 1))
	    (i64.atomic.store16 (ADDR.const 22) (local.get 1))
	    (i32.atomic.store (ADDR.const 24) (local.get 0))
	    (i64.atomic.store32 (ADDR.const 28) (local.get 1))
	    (i64.atomic.store (ADDR.const 32) (local.get 1))))`, "ADDR", addr)), transpile.Options{}, multi, `package main

import (
	"fmt"

	"prog/pkg"
	base "`+base+`"
)

func main() {
	m := pkg.New()
	for range 2 {
		fmt.Println($CALL{Loads}())
		fmt.Println($CALL{Wait}(0x04830281, 0x0887068504830281))
		fmt.Println($CALL{Wait}(0x04830282, 0x0987068504830281))
		$CALL{Store}(0x01020304, 0x1112131415161718)
		b := $CALL{Memory}()
		fmt.Printf("% x\n% x\n% x\n", b[16:24], b[24:32], b[32:40])
		$CALL{Store}(0, 0)
		base.JoinAgent(m, m) // one agent more, for the instructions
	}
}
`)
	return dir
}

// TestAtomicsAreLittleEndian requires the little-endian order of the bytes from
// every atomic load, store and wait, in a memory with addresses of either width.
// (TestGcasmAtomicRmw has the atomic instructions that read and write.) CI runs
// both on a big-endian CPU, too.
func TestAtomicsAreLittleEndian(t *testing.T) {
	t.Parallel()
	want := strings.Repeat(`129 2 131 4 641 1155 143066757 133 6 135 8 1669 2183 143066757 614467042535473793
2 2
1 1
ff 04 04 03 18 ff 18 17
04 03 02 01 18 17 16 15
18 17 16 15 14 13 12 11
`, 2)
	for _, addr := range []string{"i32", "i64"} {
		for _, multi := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/multi=%t", addr, multi), func(t *testing.T) {
				t.Parallel()
				requireOutput(t, writeAtomicByteOrderProgram(t, addr, multi), want)
			})
		}
	}
}

// TestByteOrderOfEachPort requires one of the files for the byte order of the
// memory in each package that accesses it, for every port of Go: the one of
// the order that encoding/binary has there.
func TestByteOrderOfEachPort(t *testing.T) {
	t.Parallel()
	single, multi := writeByteOrderProgram(t, false), writeAtomicByteOrderProgram(t, "i32", true)
	ports, err := exec.Command("go", "tool", "dist", "list").Output()
	if err != nil {
		t.Fatal(err)
	}
	big := 0
	for _, port := range strings.Fields(string(ports)) {
		ctxt := build.Default
		ctxt.GOOS, ctxt.GOARCH, _ = strings.Cut(port, "/")
		has := func(dir, name string) bool {
			match, err := ctxt.MatchFile(dir, name)
			if err != nil {
				t.Fatal(err)
			}
			return match
		}
		bigEndian := has(filepath.Join(ctxt.GOROOT, "src", "encoding", "binary"), "native_endian_big.go")
		if bigEndian {
			big++
		}
		for _, dir := range []string{filepath.Join(single, "pkg"), filepath.Join(multi, "pkg", "p0"), filepath.Join(multi, "pkg", "base")} {
			if has(dir, "linearmem_big.go") != bigEndian || has(dir, "linearmem_little.go") == bigEndian {
				t.Errorf("%s, %s: not the file for the byte order of the CPU", port, dir)
			}
		}
	}
	if big == 0 {
		t.Error("no port is big-endian")
	}
}
