package transpile_test

import (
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

// TestByteOrderOfEachPort requires one of the files for the byte order of the
// memory in each package of function bodies, for every port of Go: the one of
// the order that encoding/binary has there.
func TestByteOrderOfEachPort(t *testing.T) {
	t.Parallel()
	single, multi := writeByteOrderProgram(t, false), writeByteOrderProgram(t, true)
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
		for _, dir := range []string{filepath.Join(single, "pkg"), filepath.Join(multi, "pkg", "p0")} {
			if has(dir, "linearmem_big.go") != bigEndian || has(dir, "linearmem_little.go") == bigEndian {
				t.Errorf("%s, %s: not the file for the byte order of the CPU", port, dir)
			}
		}
	}
	if big == 0 {
		t.Error("no port is big-endian")
	}
}
