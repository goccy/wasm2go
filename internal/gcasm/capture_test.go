package gcasm

import (
	"bytes"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestBuildWithoutCachedListing: the bundle is the same where the Go build
// cache has the packages, but for one of them, or for all, no longer what the
// compiler printed: the go command leaves it out without a word. Where it is
// all there, nothing is compiled again, also for an import path that the
// compiler spells in another way in the names of the functions ("pkg%2ev1").
func TestBuildWithoutCachedListing(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a bundle")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the go command of the test is a shell script")
	}
	goCmd, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	const importPath = "github.com/gentest/pkg.v1"
	want := buildMultiChunk(t, "cg_crosscall", importPath)
	// With -a, the go command of the test prints all packages, for which it
	// need not compile any again.
	const printAll = `shift 2; exec "$go" build "$@"`
	for _, tc := range []struct {
		name  string
		left  string // the condition for the header line of a package it prints
		again string // what it does with -a
	}{
		{"without one package", `$2 != "` + importPath + `/p1"`, printAll},
		{"without all packages", "0", printAll},
		{"complete", "1", "echo compiled again; exit 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := `#!/bin/sh
go='` + goCmd + `'
if [ "$2" = -a ]; then ` + tc.again + `; fi
"$go" "$@" 2>&1 | awk '/^# / { left = ` + tc.left + ` } left'
`
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			got := buildMultiChunk(t, "cg_crosscall", importPath)
			if !maps.EqualFunc(got, want, bytes.Equal) {
				t.Error("the bundle is not the one with the whole listing")
			}
		})
	}
}

// TestCaptureWithoutListing: it is an error if the go command succeeds, but
// prints no listing even where it compiles all packages again. GOFLAGS=-json
// makes it print something else.
func TestCaptureWithoutListing(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"go.mod": "module unlisted\n\ngo 1.25.0\n",
		"a.go":   "package unlisted\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := captureArch(dir, "unlisted", runtime.GOARCH, "unlisted"); err != nil {
		t.Errorf("an empty package: %v", err)
	}
	t.Setenv("GOFLAGS", os.Getenv("GOFLAGS")+" -json")
	if _, _, err := captureArch(dir, "unlisted", runtime.GOARCH, "unlisted"); err == nil {
		t.Error("no error without a listing")
	}
}

// TestCaptureAmd64AtV1: the amd64 assembly is the same whatever GOAMD64
// the environment sets, and is compiled at v1, since every level uses it,
// so a population count tests runtime·x86HasPOPCNT before it uses POPCNT.
func TestCaptureAmd64AtV1(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a bundle")
	}
	var first map[string]string
	for _, level := range []string{"v1", "v2", "v3"} {
		t.Setenv("GOAMD64", level)
		asm := map[string]string{}
		for name, data := range macroBundleTree(t, "cg_numerics", "github.com/gentest/pkg", 64) {
			if filepath.Base(name) == "amd64.h" {
				asm[name] = string(data)
			}
		}
		if len(asm) == 0 {
			t.Fatal("the bundle has no amd64 assembly")
		}
		popcnt := false
		for name, text := range asm {
			counts := strings.Contains(text, "POPCNTL") || strings.Contains(text, "POPCNTQ")
			if counts && !strings.Contains(text, "x86HasPOPCNT") {
				t.Errorf("GOAMD64=%s: %s uses POPCNT without testing runtime·x86HasPOPCNT", level, name)
			}
			popcnt = popcnt || counts
		}
		if !popcnt {
			t.Errorf("GOAMD64=%s: no file counts population; the fixture no longer exercises it", level)
		}
		if first == nil {
			first = asm
			continue
		}
		for name, text := range asm {
			if first[name] != text {
				t.Errorf("GOAMD64=%s: %s differs from the one written at GOAMD64=v1", level, name)
			}
		}
		if len(asm) != len(first) {
			t.Errorf("GOAMD64=%s: %d amd64.s files, %d at GOAMD64=v1", level, len(asm), len(first))
		}
	}
}

// TestParseListingDataHeaders checks that rodata headers are captured in
// both the Go <=1.26 shape (`... SRODATA static dupok size=N`) and the
// Go 1.27 shape, which appends `align=0x..` (and also moves `align=` to
// the middle of STEXT headers). Missing the 1.27 shape dropped every
// data symbol, so each gc jump table failed with "not captured".
func TestParseListingDataHeaders(t *testing.T) {
	listing := strings.Join([]string{
		// Go 1.27
		"example.com/hy-phen/jt.F STEXT nosplit size=26 align=0x0 args=0x8 locals=0x0 funcid=0x0",
		"\t0x0000 00000 (jt.go:5)\tTEXT\texample.com/hy-phen/jt.F(SB), NOSPLIT|NOFRAME|ABIInternal, $0-8",
		"\t0x0000 00000 (jt.go:6)\tRET\t",
		"example.com/hy-phen/jt.F.jump3 SRODATA static size=16 align=0x0",
		"\t0x0000 00 00 00 00 00 00 00 00 00 00 00 00 00 00 00 00  ................",
		"\trel 0+8 t=R_ADDR example.com/hy-phen/jt.F+48",
		"\trel 8+8 t=R_ADDR example.com/hy-phen/jt.F+68",
		"example.com/hy-phen/jt..stmp_0 SRODATA static size=8 align=0x8",
		"\t0x0000 0b 00 00 00 00 00 00 00                          ........",
		"type:[10]int64 SRODATA dupok size=4 align=0x8",
		"\t0x0000 01 02 03 04                                      ....",
		// Go 1.26
		"example.com/hy-phen/jt.G STEXT size=192 args=0x8 locals=0x58 funcid=0x0 align=0x0",
		"\t0x0000 00000 (jt.go:20)\tTEXT\texample.com/hy-phen/jt.G(SB), ABIInternal, $96-8",
		"\t0x0000 00000 (jt.go:20)\tRET\t",
		"example.com/hy-phen/jt.G.jump1 SRODATA static size=8",
		"\t0x0000 00 00 00 00 00 00 00 00                          ........",
		"\trel 0+8 t=R_ADDR example.com/hy-phen/jt.G+12",
		"go:string.\"x\" SRODATA dupok size=1",
		"\t0x0000 78                                               x",
		"",
	}, "\n")
	fns, datas, err := ParseListing(listing)
	if err != nil {
		t.Fatal(err)
	}
	if len(fns) != 2 || fns[0].Name != "example.com/hy-phen/jt.F" || fns[1].Name != "example.com/hy-phen/jt.G" {
		t.Fatalf("fns = %v", fns)
	}
	if fns[0].ArgSize != 8 || fns[1].FrameSize != 96 {
		t.Errorf("TEXT sizes: F args=%d, G frame=%d", fns[0].ArgSize, fns[1].FrameSize)
	}
	byName := map[string]*DataSym{}
	for _, d := range datas {
		byName[d.Name] = d
	}
	want := map[string]struct{ size, nbytes, nrel int }{
		"example.com/hy-phen/jt.F.jump3": {16, 16, 2},
		"example.com/hy-phen/jt..stmp_0": {8, 8, 0},
		"type:[10]int64":                 {4, 4, 0},
		"example.com/hy-phen/jt.G.jump1": {8, 8, 1},
		`go:string."x"`:                  {1, 1, 0},
	}
	if len(datas) != len(want) {
		t.Errorf("captured %d data symbols, want %d", len(datas), len(want))
	}
	for name, w := range want {
		d := byName[name]
		if d == nil {
			t.Errorf("%s not captured", name)
			continue
		}
		if d.Size != w.size || len(d.Bytes) != w.nbytes || len(d.Relocs) != w.nrel {
			t.Errorf("%s: size=%d bytes=%d relocs=%d, want %d/%d/%d", name, d.Size, len(d.Bytes), len(d.Relocs), w.size, w.nbytes, w.nrel)
		}
	}
	if d := byName["example.com/hy-phen/jt.F.jump3"]; d != nil && len(d.Relocs) == 2 {
		if r := d.Relocs[1]; r.Off != 8 || r.Sym != "example.com/hy-phen/jt.F" || r.Addend != 68 {
			t.Errorf("jump3 reloc[1] = %+v", r)
		}
	}
}

// TestCaptureJumpTableLiveToolchain runs the installed go toolchain's
// -S listing over a function with a gc jump table and checks that the
// table's rodata symbol is captured, whatever the listing format of the
// toolchain in use.
func TestCaptureJumpTableLiveToolchain(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go not in PATH")
	}
	dir := t.TempDir()
	const pkgPath = "example.com/hy-phen/jt"
	src := `package jt

//go:noinline
func a(x int) int { return x }

func J(x, y int) int {
	switch x {
	case 0:
		return a(y)
	case 1:
		return a(y+1) * 3
	case 2:
		return a(y * 2)
	case 3:
		return a(y - 7)
	case 4:
		return a(y ^ 5)
	case 5:
		return a(y | 9)
	case 6:
		return a(y & 3)
	case 7:
		return a(y << 2)
	case 8:
		return a(y >> 1)
	}
	return 0
}
`
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module "+pkgPath+"\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "jt.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		fns, datas, err := captureArch(dir, pkgPath, arch)
		if err != nil {
			t.Fatalf("%s: %v", arch, err)
		}
		var jumpRef string
		for _, f := range fns {
			if f.Name != pkgPath+".J" {
				continue
			}
			for _, in := range f.Insns {
				if i := strings.Index(in.Text, pkgPath+".J.jump"); i >= 0 {
					jumpRef = in.Text[i:]
					jumpRef = jumpRef[:strings.Index(jumpRef, "(SB)")]
				}
			}
		}
		if jumpRef == "" {
			t.Logf("%s: toolchain emitted no jump table for J; nothing to check", arch)
			continue
		}
		found := false
		for _, d := range datas {
			if d.Name == jumpRef {
				found = true
				if len(d.Relocs) != 9 {
					t.Errorf("%s: %s has %d relocs, want 9", arch, jumpRef, len(d.Relocs))
				}
			}
		}
		if !found {
			t.Errorf("%s: jump table %s not captured (%d data symbols)", arch, jumpRef, len(datas))
		}
	}
}
