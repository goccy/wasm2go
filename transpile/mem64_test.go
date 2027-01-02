package transpile_test

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// buildMem64 transpiles the memory64 fixture and materializes a runnable
// module around the given main body.
func buildMem64(t *testing.T, fixture, mainBody string) string {
	t.Helper()
	return buildMem64Main(t, fixture, "package main\n\nimport (\n\t\"fmt\"\n\n\t\"m64test/pkg\"\n)\n\nfunc main() {\n"+mainBody+"}\n", transpile.Options{})
}

// buildMem64With is buildMem64 with transpile options (Package and
// OutputImportPath are set here).
func buildMem64With(t *testing.T, fixture, mainBody string, opts transpile.Options) string {
	t.Helper()
	return buildMem64Main(t, fixture, "package main\n\nimport (\n\t\"fmt\"\n\n\t\"m64test/pkg\"\n)\n\nfunc main() {\n"+mainBody+"}\n", opts)
}

// buildMem64Main is buildMem64 with the whole main.go source and transpile
// options (Package and OutputImportPath are set here).
func buildMem64Main(t *testing.T, fixture, mainSrc string, opts transpile.Options) string {
	t.Helper()
	return buildMem64Bin(t, testfixture.Wasm(t, fixture), mainSrc, opts)
}

// buildMem64Bin is buildMem64Main with the module itself.
func buildMem64Bin(t *testing.T, bin []byte, mainSrc string, opts transpile.Options) string {
	t.Helper()
	dir := t.TempDir()
	addTranslated(t, dir, "pkg", bin, opts)
	for name, src := range map[string]string{"go.mod": "module m64test\n\ngo 1.25.0\n", "main.go": mainSrc} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// addTranslated adds the module bin to the program in dir as its package pkg.
func addTranslated(t *testing.T, dir, pkg string, bin []byte, opts transpile.Options) {
	t.Helper()
	var buf bytes.Buffer
	opts.Package, opts.OutputImportPath = pkg, "m64test/"+pkg
	res, err := transpile.Transpile(bytes.NewReader(bin), &buf, opts)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	requireAmd64Baseline(t, res.Files)
	w := func(rel string, data []byte) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if buf.Len() > 0 {
		w(pkg+"/gen.go", buf.Bytes())
	}
	for _, set := range []map[string][]byte{res.Files, res.Sidecars, res.AuxFiles} {
		for name, data := range set {
			if len(data) == 0 {
				continue
			}
			w(pkg+"/"+name, data)
		}
	}
}

func runMem64(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command("go", "run", ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go run: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestMem64Semantics pins the memory64 core semantics end to end: i64
// addressing (including dynamic i64 index arithmetic and memarg
// offsets), i64 memory.size/grow, bulk ops, an i64.const-placed data
// segment, and the SIMD memory family. Expectations are computed by
// hand from the fixture — wazero has no memory64 support to diff
// against.
func TestMem64Semantics(t *testing.T) {
	t.Parallel()
	dir := buildMem64(t, "cg_mem64.wasm", `	m := pkg.New()
	fmt.Println(m.Rw(100, 0x1122334455667788))
	fmt.Println(m.Rw8(200, -1))
	fmt.Println(m.Rwidx(1000, 7, 42))
	fmt.Println(m.Size())
	fmt.Println(m.Grow(3))
	fmt.Println(m.Size())
	fmt.Println(m.Grow(-1))
	fmt.Println(m.Bulk(300, 400))
	fmt.Println(m.Dataseg())
	fmt.Println(uint64(m.Vmem(500)))
	fmt.Println(m.Vwiden())
	fmt.Println(uint32(m.Vsplat(600)))
	fmt.Println(uint32(m.Vlane(700)))
`)
	got := runMem64(t, dir)
	// Expectations:
	//   rw:      the stored i64 read back            -> 0x1122334455667788
	//   rw8:     0xff sign-extends to -1
	//   rwidx:   42
	//   size:    2 pages initially
	//   grow(3): previous count 2; size then 5
	//   grow(-1): -1 (negative delta refused)
	//   bulk:    0xa5 = 165
	//   dataseg: bytes 01..08 little-endian          -> 0x0807060504030201
	//   vmem:    lane 1 of the stored constant       -> 0x99aabbccddeeff00
	//   vwiden:  byte 8 of the segment (0x08) sign-extended -> 8
	//   vsplat:  lane 3 of splat(0x0badf00d)         -> 0x0badf00d
	//   vlane:   lane 2 got the loaded word          -> 0x11223344
	expect := []string{
		fmt.Sprintf("%d", int64(0x1122334455667788)),
		"-1",
		"42",
		"2",
		"2",
		"5",
		"-1",
		"165",
		fmt.Sprintf("%d", int64(0x0807060504030201)),
		fmt.Sprintf("%d", uint64(0x99aabbccddeeff00)),
		"8",
		fmt.Sprintf("%d", uint32(0x0badf00d)),
		fmt.Sprintf("%d", uint32(0x11223344)),
	}
	if got != strings.Join(expect, "\n") {
		t.Errorf("mem64 semantics diverge:\ngot:\n%s\nwant:\n%s", got, strings.Join(expect, "\n"))
	}
}

// TestMem64LoadsAndStores runs the loads and stores of every type and width
// at i64 addresses. The bytes that they read, or leave, differ from each other.
func TestMem64LoadsAndStores(t *testing.T) {
	t.Parallel()
	const src = `package main

import (
	"fmt"
	"math"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
	const all = -0x7e7d7c7b7a797878 // 0x8182838485868788
	pkg.SI64(m, 100, all)
	fmt.Printf("%x %x %x %x %x\n", uint32(pkg.LI32(m, 100)), uint32(pkg.LI328s(m, 100)), uint32(pkg.LI328u(m, 100)),
		uint32(pkg.LI3216s(m, 100)), uint32(pkg.LI3216u(m, 100)))
	fmt.Printf("%x %x %x\n", uint64(pkg.LI64(m, 100)), uint64(pkg.LI648s(m, 100)), uint64(pkg.LI648u(m, 100)))
	fmt.Printf("%x %x\n", uint64(pkg.LI6416s(m, 100)), uint64(pkg.LI6416u(m, 100)))
	fmt.Printf("%x %x\n", uint64(pkg.LI6432s(m, 100)), uint64(pkg.LI6432u(m, 100)))
	fmt.Printf("%x %x\n", math.Float32bits(pkg.LF32(m, 100)), math.Float64bits(pkg.LF64(m, 100)))
	stored := func(v uint64) {
		fmt.Printf("%x in %x\n", v, uint64(pkg.LI64(m, 100)))
		pkg.SI64(m, 100, all)
	}
	stored(uint64(pkg.SI32(m, 100, 0x11121314)))
	stored(uint64(pkg.SI32_8(m, 100, 0x1192)))
	stored(uint64(pkg.SI32_16(m, 100, 0x119293)))
	stored(uint64(pkg.SI64_8(m, 100, 0x1192)))
	stored(uint64(pkg.SI64_16(m, 100, 0x119293)))
	stored(uint64(pkg.SI64_32(m, 100, 0x1192939495)))
	stored(uint64(math.Float32bits(pkg.SF32(m, 100, 1.5))))
	stored(math.Float64bits(pkg.SF64(m, 100, -2.5)))
	fmt.Println(pkg.LOffset(m, 0), pkg.SOffset(m, 300, 42), pkg.LConstbase(m))
	fmt.Println(pkg.MemSize(m), pkg.MemGrow(m, 3), pkg.MemGrow(m, -1), pkg.MemSize(m))
}
`
	requireOfEachLayout(t, testfixture.Wasm(t, "cg_mem64_memops"), src, `85868788 ffffff88 88 ffff8788 8788
8182838485868788 ffffffffffffff88 88
ffffffffffff8788 8788
ffffffff85868788 85868788
85868788 8182838485868788
11121314 in 8182838411121314
92 in 8182838485868792
9293 in 8182838485869293
92 in 8182838485868792
9293 in 8182838485869293
92939495 in 8182838492939495
3fc00000 in 818283843fc00000
c004000000000000 in c004000000000000
202050057 42 269422093
2 2 -1 5`)
}

// TestMem64BeyondFourGiB proves the point of memory64: grow the linear
// memory past wasm32's 4 GiB ceiling and read/write above it. The test
// allocates ~4.1 GiB, so it is skipped in -short runs (CI included
// only on beefy runners).
func TestMem64BeyondFourGiB(t *testing.T) {
	if testing.Short() {
		t.Skip("allocates >4GiB; skipped in -short")
	}
	// 2 initial pages; +65536 pages lands at 4 GiB + 128 KiB, so the
	// address 1<<32 is in bounds — one byte past everything wasm32
	// can ever express.
	// The module declares no maximum: Memory64Max raises its limit past
	// the 4 GiB default.
	dir := buildMem64With(t, "cg_mem64big.wasm", `	m := pkg.New()
	fmt.Println(m.Grow(65536))
	fmt.Println(m.Rw(1<<32, 424242))
`, transpile.Options{Memory64Max: 8 << 30})
	got := runMem64(t, dir)
	lines := strings.Split(got, "\n")
	if len(lines) != 2 {
		t.Fatalf("unexpected output: %q", got)
	}
	if lines[0] == "-1" {
		t.Skip("host refused a >4GiB linear memory")
	}
	if lines[1] != "424242" {
		t.Errorf("read past 4GiB: got %s, want 424242", lines[1])
	}
}

// TestMem64Wasip1Hello runs a real wasm64-wasip1 binary — C compiled
// with clang -target wasm64-wasip1 against a wasm64 C library (8-byte
// pointers, widened all-i64 WASI import ABI) — and pins printf/malloc
// through the *64 wasip1 bindings.
//
// testdata/wasip1_mem64_hello.wasm is checked in because building it
// needs the wasm64 sysroot (not shipped in wasi-sdk); its source:
//
//	#include <stdio.h>
//	#include <stdlib.h>
//	#include <string.h>
//	int main(void) {
//		printf("hello wasm64: sizeof(void*)=%zu sizeof(size_t)=%zu\n",
//		       sizeof(void *), sizeof(size_t));
//		size_t n = 64ull * 1024 * 1024;
//		char *p = malloc(n);
//		if (!p) { puts("malloc failed"); return 1; }
//		memset(p, 0xa5, n);
//		printf("malloc(%zu) ok, p[last]=%d\n", n, p[n-1]);
//		free(p);
//		return 0;
//	}
//
// It runs both as single-file output and as multi-package output, where
// the exports are free functions of the main package: the multi-package
// run checks that wasm64 multi-package output with WASI runs. Both outputs
// also build for every system the native WASI has files of, whatever the
// host is: each of those files reaches the output, in single-file output
// without the functions that nothing uses.
func TestMem64Wasip1Hello(t *testing.T) {
	const want = "hello wasm64: sizeof(void*)=8 sizeof(size_t)=8\nmalloc(67108864) ok, p[last]=-91"
	t.Parallel()
	dir := writeMem64Wasip1(t, "../testdata/wasip1_mem64_hello.wasm", "pkg.Start(pkg.NewWithWASI(base.NewWASI(base.HostWASIConfig())))",
		codegen.WithMultiPackageThreshold(transpile.Options{}, 0), "m64wasi/pkg/base")
	if got := runMem64(t, dir); got != want {
		t.Errorf("multi-package output:\ngot:  %q\nwant: %q", got, want)
	}
	single := writeMem64Wasip1(t, "../testdata/wasip1_mem64_hello.wasm", "m := pkg.NewWithWASI(pkg.NewWASI(pkg.HostWASIConfig()))\n\tm.Start()", transpile.Options{})
	if got := runMem64(t, single); got != want {
		t.Errorf("single-file output:\ngot:  %q\nwant: %q", got, want)
	}
	for _, target := range []struct{ os, arch string }{
		{"linux", runtime.GOARCH}, // the output has no assembly for other architectures (TestMain)
		{"darwin", runtime.GOARCH},
		{"windows", runtime.GOARCH},
		{"linux", "386"},
	} {
		for _, dir := range []string{dir, single} {
			cmd := exec.Command("go", "build", "-o", os.DevNull, ".")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GOOS="+target.os, "GOARCH="+target.arch, "CGO_ENABLED=0")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%v go build: %v\n%s", target, err, out)
			}
		}
	}
}

// TestMem64Wasip1CppException runs C++ compiled for wasm64-wasip1 with
// -fwasm-exceptions against the wasm64 libc++/libc++abi/libunwind
// runtimes: typed catches (std::runtime_error, a user struct), a
// catch-all, and unwinding through std::string/vector/unique_ptr — the
// exception-handling surface llama.cpp's loader depends on.
//
// testdata/wasip1_mem64_cpp_eh.wasm is checked in because building it
// needs the wasm64 sysroot + EH runtimes; its source:
//
//	#include <cstdio>
//	#include <stdexcept>
//	#include <string>
//	#include <vector>
//	#include <memory>
//	struct Custom { int code; };
//	static int work(int mode) {
//		try {
//			if (mode == 0) throw std::runtime_error("gguf load failed");
//			if (mode == 1) throw Custom{42};
//			if (mode == 2) throw std::string("plain");
//			return 7;
//		} catch (const std::runtime_error &e) {
//			std::printf("runtime_error: %s\n", e.what());
//			return 1;
//		} catch (const Custom &c) {
//			std::printf("custom: %d\n", c.code);
//			return 2;
//		} catch (...) {
//			std::puts("catch-all");
//			return 3;
//		}
//	}
//	int main() {
//		std::vector<std::unique_ptr<std::string>> v;
//		for (int i = 0; i < 4; i++) {
//			v.emplace_back(std::make_unique<std::string>("iter " + std::to_string(work(i))));
//		}
//		for (auto &s : v) std::printf("%s\n", s->c_str());
//		std::printf("sizeof(void*)=%zu\n", sizeof(void *));
//		return 0;
//	}
func TestMem64Wasip1CppException(t *testing.T) {
	t.Parallel()
	// The wasm imports the env.__cpp_exception tag alongside wasi, so
	// the constructor takes an (unused, tag-only) env interface too.
	got := runMem64Wasip1(t, "../testdata/wasip1_mem64_cpp_eh.wasm",
		"m := pkg.NewWithWASI(pkg.NewWASI(pkg.HostWASIConfig()), nil)\n\tm.Start()")
	want := strings.Join([]string{
		"runtime_error: gguf load failed",
		"custom: 42",
		"catch-all",
		"iter 1",
		"iter 2",
		"iter 3",
		"iter 7",
		"sizeof(void*)=8",
	}, "\n")
	if got != want {
		t.Errorf("wasip1 mem64 C++ EH output:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

// runMem64Wasip1 transpiles a checked-in wasm64-wasip1 fixture and runs
// it with the given constructor statement(s) as the main body.
// imports are the packages main.go imports besides m64wasi/pkg.
func runMem64Wasip1(t *testing.T, fixture, mainBody string, imports ...string) string {
	t.Helper()
	return runMem64(t, writeMem64Wasip1(t, fixture, mainBody, transpile.Options{}, imports...))
}

// writeMem64Wasip1 writes the program runMem64Wasip1 runs, translated with opts
// (Package and OutputImportPath are set here), into a new directory and returns
// it.
func writeMem64Wasip1(t *testing.T, fixture, mainBody string, opts transpile.Options, imports ...string) string {
	t.Helper()
	bin, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	m, err := transpile.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	opts.Package, opts.OutputImportPath = "pkg", "m64wasi/pkg"
	res, err := transpile.Translate(&buf, m, opts)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	dir := t.TempDir()
	w := func(rel string, data []byte) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w("go.mod", []byte("module m64wasi\n\ngo 1.25.0\n"))
	if buf.Len() > 0 {
		w("pkg/gen.go", buf.Bytes())
	}
	for _, set := range []map[string][]byte{res.Files, res.Sidecars, res.AuxFiles} {
		for name, data := range set {
			if len(data) == 0 {
				continue
			}
			w("pkg/"+name, data)
		}
	}
	importLines := "\t\"m64wasi/pkg\"\n"
	for _, p := range imports {
		importLines += "\t\"" + p + "\"\n"
	}
	w("main.go", []byte("package main\n\nimport (\n"+importLines+")\n\nfunc main() {\n\t"+mainBody+"\n}\n"))
	return dir
}
