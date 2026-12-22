package transpile_test

import (
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/transpile"
)

// TestMem64GrowPastHostInt pins memory.grow on a 32-bit host, where a
// slice's length is an int: growing a memory64 memory past 2 GiB, which
// the module's limit of 64 GiB allows, returns -1 instead of panicking,
// and the memory stays as it was, still able to grow within the host's
// reach. memory.grow tells why it refused on stderr, which the test leaves
// out: it compares the program's standard output.
func TestMem64GrowPastHostInt(t *testing.T) {
	if strconv.IntSize != 32 {
		t.Skip("only a 32-bit host has memories its slices cannot hold")
	}
	dir := buildMem64Main(t, "cg_mem64_instance_limit_wasi.wat", `package main

import (
	"fmt"

	"m64test/pkg"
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
	m := pkg.NewWithWASI(pkg.NewWASI(pkg.HostWASIConfig()))
	run("grow to 5 GiB", func() any { return m.Grow(5<<14 - 1) })
	run("grow to 2 GiB", func() any { return m.Grow(1<<15 - 1) })
	run("grow 1", func() any { return m.Grow(1) })
	run("load8 0", func() any { return m.Load8(0) })
}
`, transpile.Options{Memory64Max: 64 << 30})
	cmd := exec.Command("go", "run", ".")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("go run: %v\n%s%s", err, out, exit.Stderr)
		}
		t.Fatalf("go run: %v", err)
	}
	got := strings.TrimSpace(string(out))
	want := strings.Join([]string{
		"grow to 5 GiB: -1",
		"grow to 2 GiB: -1",
		"grow 1: 1",
		"load8 0: 0",
	}, "\n")
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}
