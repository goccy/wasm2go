package codegen_test

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// TestMem64LargeConstAddress translates a memory64 module whose constant
// addresses go through the table of large constants, one of them above
// 4 GiB: the program reads the one below the memory's end and traps on
// the other, and it builds for a 32-bit host, whose uintptr cannot hold
// the large one.
func TestMem64LargeConstAddress(t *testing.T) {
	bin := testfixture.Wasm(t, "mem64_large_const_address.wasm")
	mod, err := wasm.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	res, err := codegen.Translate(&buf, mod, codegen.Options{Package: "pkg", OutputImportPath: "gentest/pkg"})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	if !strings.Contains(buf.String(), "4294967304") {
		t.Fatal("the address above 4 GiB is not in the generated code")
	}
	main := `package main

import (
	"fmt"

	"gentest/pkg"
)

func main() {
	m := pkg.New()
	fmt.Println("near", m.Near())
	defer func() { fmt.Println("far traps:", recover() != nil) }()
	m.Far()
}
`
	got := runGoSnippetNoRace(t, buf.String(), main, res.Sidecars, filesWithAux(res))
	if want := "near 7\nfar traps: true\n"; got != want {
		t.Errorf("output %q, want %q", got, want)
	}

	dir := writeGoSnippet(t, buf.String(), main, res.Sidecars, filesWithAux(res))
	cmd := exec.Command("go", "build", "-o", os.DevNull, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=386", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("build for linux/386: %v\n%s", err, out)
	}
}
