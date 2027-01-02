package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"flag"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// resetFlags creates a fresh flag.CommandLine so that the flags declared in
// main() can be registered again in the next call. main() uses the package-
// level flag.Bool/flag.String functions which register into flag.CommandLine.
func resetFlags() {
	flag.CommandLine = flag.NewFlagSet(os.Args[0], flag.ExitOnError)
}

// arithWasm returns a path to a compiled arith.wasm fixture.
func arithWasm(t *testing.T) string {
	t.Helper()
	return testfixture.WasmPath(t, "arith")
}

func memoryWasm(t *testing.T) string {
	t.Helper()
	return testfixture.WasmPath(t, "memory")
}

func helloWasm(t *testing.T) string {
	t.Helper()
	return testfixture.WasmPath(t, "hello")
}

func ssaWasm(t *testing.T) string {
	t.Helper()
	return testfixture.WasmPath(t, "ssa_cf")
}

// captureStdout redirects os.Stdout to a buffer for the duration of f, then
// restores it and returns what was written.
func captureStdout(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	old := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = old }()

	done := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		tmp := make([]byte, 4096)
		for {
			n, err := r.Read(tmp)
			if n > 0 {
				buf.Write(tmp[:n])
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					t.Errorf("captureStdout read pipe: %v", err)
				}
				break
			}
			if n == 0 {
				break
			}
		}
		done <- buf.String()
	}()

	f()
	if err := w.Close(); err != nil {
		t.Errorf("captureStdout close pipe: %v", err)
	}
	return <-done
}

// captureStderr redirects os.Stderr for the duration of f.
func captureStderr(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	old := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = old }()

	done := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		tmp := make([]byte, 4096)
		for {
			n, err := r.Read(tmp)
			if n > 0 {
				buf.Write(tmp[:n])
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					t.Errorf("captureStderr read pipe: %v", err)
				}
				break
			}
			if n == 0 {
				break
			}
		}
		done <- buf.String()
	}()

	f()
	if err := w.Close(); err != nil {
		t.Errorf("captureStderr close pipe: %v", err)
	}
	return <-done
}

// runMain sets os.Args and calls main(). It panics (via the flag package's
// ExitOnError) or os.Exit on error paths; use runMainErr for error paths.
func runMain(t *testing.T, args ...string) {
	t.Helper()
	resetFlags()
	os.Args = append([]string{"wasm2go"}, args...)
	main()
}

// TestStdinInput tests that when -i is omitted, main reads from os.Stdin.
func TestStdinInput(t *testing.T) {
	// Open the arith.wasm file and pipe it via os.Stdin.
	f, err := os.Open(arithWasm(t))
	if err != nil {
		t.Fatalf("open wasm: %v", err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Errorf("close wasm file: %v", err)
		}
	})

	oldStdin := os.Stdin
	os.Stdin = f
	defer func() { os.Stdin = oldStdin }()

	out := captureStdout(t, func() {
		runMain(t, "-import", "example.com/test/pkg")
	})
	if !strings.Contains(out, "package wasm2go") {
		t.Errorf("stdin path output missing 'package wasm2go'; got:\n%s", out[:min(len(out), 300)])
	}
}

// TestTranslateToStdout tests the default path: -i FILE, output goes to stdout.
func TestTranslateToStdout(t *testing.T) {
	out := captureStdout(t, func() {
		runMain(t, "-i", arithWasm(t), "-import", "example.com/test/pkg")
	})
	if !strings.Contains(out, "package wasm2go") {
		t.Errorf("stdout missing 'package wasm2go'; got:\n%s", out[:min(len(out), 500)])
	}
	// Must be valid Go.
	fset := token.NewFileSet()
	if _, err := parser.ParseFile(fset, "out.go", out, parser.ParseComments); err != nil {
		t.Fatalf("output is not valid Go: %v", err)
	}
}

// TestTranslateWithPkg tests the -pkg flag changes the package name.
func TestTranslateWithPkg(t *testing.T) {
	out := captureStdout(t, func() {
		runMain(t, "-i", arithWasm(t), "-pkg", "mymod", "-import", "example.com/test/mymod")
	})
	if !strings.Contains(out, "package mymod") {
		t.Errorf("stdout missing 'package mymod'")
	}
}

// TestTranslateToFile tests -i and -o flags.
func TestTranslateToFile(t *testing.T) {
	outFile := filepath.Join(t.TempDir(), "out.go")
	runMain(t, "-i", arithWasm(t), "-o", outFile, "-import", "example.com/test/pkg")

	data, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("reading output: %v", err)
	}
	if !strings.Contains(string(data), "package wasm2go") {
		t.Errorf("output file missing expected package declaration")
	}
}

// With -out-dir, a module that fits one package gives the files that it gives
// with -o.
func TestTranslateToDirectory(t *testing.T) {
	files := func(dir string) map[string]string {
		got := map[string]string{}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			data, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			got[e.Name()] = string(data)
		}
		return got
	}
	want, got := t.TempDir(), t.TempDir()
	runMain(t, "-i", arithWasm(t), "-o", filepath.Join(want, "module.go"), "-pkg", "mymod", "-import", "example.com/test/mymod")
	runMain(t, "-i", arithWasm(t), "-out-dir", got, "-pkg", "mymod", "-import", "example.com/test/mymod")
	if w, g := files(want), files(got); len(w) < 2 || !maps.Equal(w, g) {
		t.Errorf("files %v, want %v and more than one", slices.Sorted(maps.Keys(g)), slices.Sorted(maps.Keys(w)))
	}
}

// What cannot be written is an error, and an output has no companions without
// its main file.
func TestWriteOutputErrors(t *testing.T) {
	for _, c := range []struct {
		name        string
		out, outDir string // in the directory of the test, which has "file" and "dir"
		multi       bool
		companion   string
	}{
		{name: "a directory as the main file", out: "/", companion: "x.go"},
		{name: "the main file named like another file", out: "/Decls.go", companion: "decls.go"},
		{name: "a directory as another file", multi: true, companion: "dir"},
		{name: "a file as the directory", outDir: "/file", companion: "x.go"},
		{name: "a file as the directory of several packages", outDir: "/file", multi: true, companion: "base/base.go"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := errors.Join(os.WriteFile(filepath.Join(dir, "file"), nil, 0644), os.Mkdir(filepath.Join(dir, "dir"), 0755)); err != nil {
				t.Fatal(err)
			}
			if c.out != "" {
				c.out = dir + c.out
			}
			if err := writeOutput(c.out, dir+c.outDir, c.multi, nil, transpile.Result{Files: map[string][]byte{c.companion: nil}}); err == nil {
				t.Error("no error")
			}
			if left, err := os.ReadDir(dir); err != nil || len(left) != 2 {
				t.Errorf("the directory has %v, %v", left, err)
			}
		})
	}
	cmd := buildAndRun(t, "-i", arithWasm(t), "-o", t.TempDir(), "-import", "example.com/test/pkg")
	if cmd.ProcessState.ExitCode() == 0 {
		t.Error("the command does not fail")
	}
}

// A translation that fails leaves the output of an earlier one.
func TestFailedTranslationKeepsOutput(t *testing.T) {
	outFile := filepath.Join(t.TempDir(), "out.go")
	if err := os.WriteFile(outFile, []byte("package old\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cmd := buildAndRun(t, "-i", arithWasm(t), "-o", outFile, "-import", "example.com/test/pkg", "-asm-overrides", outFile+".missing")
	if cmd.ProcessState.ExitCode() == 0 {
		t.Error("no error without the file of -asm-overrides")
	}
	if got, err := os.ReadFile(outFile); err != nil || string(got) != "package old\n" {
		t.Errorf("the output is %q, %v", got, err)
	}
}

func TestDumpOfTag(t *testing.T) {
	in := filepath.Join(t.TempDir(), "tag.wasm")
	if err := os.WriteFile(in, testfixture.WasmOf(t, `(module (tag (export "t")))`), 0644); err != nil {
		t.Fatal(err)
	}
	out := captureStderr(t, func() { runMain(t, "-i", in, "-dump") })
	if !strings.Contains(out, `tag "t" -> 0`) {
		t.Errorf("-dump output:\n%s", out)
	}
}

// TestDumpFlag tests the -dump flag which prints module summary to stderr.
func TestDumpFlag(t *testing.T) {
	stderrOut := captureStderr(t, func() {
		runMain(t, "-i", arithWasm(t), "-dump")
	})
	if !strings.Contains(stderrOut, "functions:") {
		t.Errorf("-dump output missing 'functions:'; got:\n%s", stderrOut)
	}
	if !strings.Contains(stderrOut, "exports:") {
		t.Errorf("-dump output missing 'exports:'")
	}
}

// TestDumpFlagWithMemory tests -dump on a module with memory.
func TestDumpFlagWithMemory(t *testing.T) {
	out := captureStderr(t, func() {
		runMain(t, "-i", memoryWasm(t), "-dump")
	})
	if !strings.Contains(out, "memories:") {
		t.Errorf("-dump output missing 'memories:'; got:\n%s", out)
	}
	if !strings.Contains(out, "datas:") {
		t.Errorf("-dump output missing 'datas:'")
	}
}

// TestSSAOutput drives the SSA-targeted fixture and checks the output is
// valid Go. The SSA pipeline is always on; this is just a smoke test
// confirming the CLI still produces a compileable file.
func TestSSAOutput(t *testing.T) {
	out := captureStdout(t, func() {
		runMain(t, "-i", ssaWasm(t), "-import", "example.com/test/pkg")
	})
	if !strings.Contains(out, "package wasm2go") {
		t.Errorf("ssa output missing 'package wasm2go'")
	}
	fset := token.NewFileSet()
	if _, err := parser.ParseFile(fset, "out.go", out, parser.ParseComments); err != nil {
		t.Fatalf("ssa output is not valid Go: %v", err)
	}
}

// TestNativeWASIDefault confirms the auto-on native wasip1 emission via
// the CLI.
func TestNativeWASIDefault(t *testing.T) {
	out := captureStdout(t, func() {
		runMain(t, "-i", helloWasm(t), "-import", "example.com/test/pkg")
	})
	if !strings.Contains(out, "package wasm2go") {
		t.Errorf("native-wasi output missing package decl")
	}
}

// moduleDir returns the directory of a new Go module.
func moduleDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/some-mod/v2\n\ngo 1.25.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestImportPathOf(t *testing.T) {
	mod := moduleDir(t)
	for dir, want := range map[string]string{
		"":          "example.com/some-mod/v2",
		"gen":       "example.com/some-mod/v2/gen",
		"new/a/gen": "example.com/some-mod/v2/new/a/gen",
	} {
		if got, err := importPathOf(filepath.Join(mod, dir)); err != nil || got != want {
			t.Errorf("%q: got %q, %v, want %q", dir, got, err, want)
		}
	}
	if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte("modul"), 0644); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]string{
		string(filepath.Separator): "is not in a Go module",
		mod:                        "unknown directive: modul",
	} {
		if got, err := importPathOf(dir); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %q, %v, want the error %q", dir, got, err, want)
		}
	}
}

// The output of several packages builds where the command found out what they
// are imported as.
func TestSeveralPackagesWithoutImport(t *testing.T) {
	code := append([]byte{0}, bytes.Repeat([]byte{0x01}, multiFileThreshold)...) // no locals, nops
	code = append(code, 0x0b)
	code = append(binary.AppendUvarint([]byte{1}, uint64(len(code))), code...)
	bin := []byte("\x00asm\x01\x00\x00\x00\x01\x04\x01\x60\x00\x00\x03\x02\x01\x00\x07\x05\x01\x01f\x00\x00\x0a")
	bin = append(binary.AppendUvarint(bin, uint64(len(code))), code...)
	in, mod := filepath.Join(t.TempDir(), "large.wasm"), moduleDir(t)
	if err := os.WriteFile(in, bin, 0644); err != nil {
		t.Fatal(err)
	}
	runMain(t, "-i", in, "-out-dir", filepath.Join(mod, "gen"), "-pkg", "gen", "-pure")
	build := exec.Command("go", "build", "./...")
	build.Dir = mod
	if out, err := build.CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}

// TestMissingInput tests error when input file does not exist.
func TestMissingInput(t *testing.T) {
	cmd := buildAndRun(t, "-i", "/nonexistent/file.wasm", "-import", "example.com/test/pkg")
	if cmd.ProcessState.ExitCode() == 0 {
		t.Errorf("expected non-zero exit for missing input")
	}
}

// TestBadWasm tests error on a non-wasm file.
func TestBadWasm(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bad.wasm")
	if err := os.WriteFile(bad, []byte("not a wasm file"), 0644); err != nil {
		t.Fatal(err)
	}
	cmd := buildAndRun(t, "-i", bad, "-import", "example.com/test/pkg")
	if cmd.ProcessState.ExitCode() == 0 {
		t.Errorf("expected non-zero exit for invalid wasm")
	}
}

// TestBulkExportPrefix exercises the -bulk-export-prefix flag.
func TestBulkExportPrefix(t *testing.T) {
	bin := testfixture.WasmPath(t, "wexports")
	out := captureStdout(t, func() {
		runMain(t, "-i", bin, "-import", "example.com/test/pkg",
			"-bulk-export-prefix", "w_")
	})
	if !strings.Contains(out, "func Inv_0_0(") {
		t.Errorf("bulk-export-prefix output missing per-export Inv_ functions")
	}
	notes := captureStderr(t, func() {
		runMain(t, "-i", bin, "-o", filepath.Join(t.TempDir(), "out.go"), "-bulk-export-prefix", "x_")
	})
	if want := "wasm2go: BulkExportPrefix \"x_\" matched zero exports\n"; notes != want {
		t.Errorf("stderr has %q, want %q", notes, want)
	}
}

// TestKeepDeadFuncs exercises the -keep-dead-funcs flag.
func TestKeepDeadFuncs(t *testing.T) {
	bin := testfixture.WasmPath(t, "deadfunc")
	out := captureStdout(t, func() {
		runMain(t, "-i", bin, "-import", "example.com/test/pkg", "-keep-dead-funcs")
	})
	if !strings.Contains(out, "package wasm2go") {
		t.Errorf("-keep-dead-funcs output missing package decl")
	}
}

// TestEntryExports exercises the -entry-exports flag (which replaces the
// old WASM2GO_ENTRY_EXPORTS env var). NONE means no export is a DCE
// root; only start/table/transitive call roots survive.
func TestEntryExports(t *testing.T) {
	for _, v := range []string{"add", "NONE"} {
		v := v
		t.Run(v, func(t *testing.T) {
			out := captureStdout(t, func() {
				runMain(t, "-i", arithWasm(t), "-import", "example.com/test/pkg",
					"-entry-exports", v)
			})
			if !strings.Contains(out, "package wasm2go") {
				t.Errorf("-entry-exports=%s output missing package decl", v)
			}
		})
	}
}

// buildAndRun compiles the wasm2go binary and runs it with args.
// It returns the completed exec.Cmd (with ProcessState set).
// This is used for error-path tests where fail() calls os.Exit.
func buildAndRun(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "wasm2go_test_bin")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = "."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	cmd := exec.Command(bin, args...)
	// An ExitError is the expected failure path — the test inspects
	// cmd.ProcessState.ExitCode separately. Any other error (process
	// failed to start, lost stdio, etc.) is fatal because ExitCode
	// would be meaningless.
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("cmd.Run: %v", err)
		}
	}
	return cmd
}

// TestPrintSummaryWithStart tests the printSummary path for a module with a
// start function. We use the cli_start.wat fixture which has a start section.
func TestPrintSummaryWithStart(t *testing.T) {
	p := testfixture.WasmPath(t, "cli_start")
	out := captureStderr(t, func() {
		runMain(t, "-i", p, "-dump")
	})
	if !strings.Contains(out, "start:") {
		t.Errorf("dump output missing 'start:'; got:\n%s", out)
	}
}

// TestDumpWithElements tests a module that has an element section.
func TestDumpWithElements(t *testing.T) {
	p := testfixture.WasmPath(t, "vtable_dispatch")
	out := captureStderr(t, func() {
		runMain(t, "-i", p, "-dump")
	})
	if !strings.Contains(out, "elements:") {
		t.Errorf("dump output missing 'elements:'; got:\n%s", out)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// TestPromotionReport writes the SSA memory-promotion JSON next to
// the generated code, and a summary of it to stderr.
func TestPromotionReport(t *testing.T) {
	for _, fixture := range []string{"cg_simd_loop", "arith"} { // arith has no memory
		dir := t.TempDir()
		rep := filepath.Join(dir, "prom.json")
		out := filepath.Join(dir, "out.go")
		summary := captureStderr(t, func() {
			runMain(t, "-i", testfixture.WasmPath(t, fixture), "-import", "example.com/test/pkg", "-o", out, "-promotion-report", rep)
		})
		if !strings.Contains(summary, "memory promotion summary") {
			t.Errorf("%s: no summary on stderr: %q", fixture, summary)
		}
		b, err := os.ReadFile(rep)
		if err != nil {
			t.Fatalf("%s: report not written: %v", fixture, err)
		}
		if !strings.Contains(string(b), "{") {
			t.Fatalf("%s: report not JSON-shaped: %.120s", fixture, b)
		}
	}
}

// A translation without defects says nothing: the module accesses memory, has
// SIMD, and has a function that nothing uses.
func TestTranslationIsQuiet(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.wasm")
	if err := os.WriteFile(in, testfixture.WasmOf(t, `(module
		(memory 1)
		(func $unused (result i32) (i32.const 1))
		(func (export "sum") (param i32) (result i32)
			(i32.add
				(i32.load (local.get 0))
				(i32x4.extract_lane 0 (i32x4.add (v128.load (local.get 0)) (v128.load offset=16 (local.get 0)))))))`), 0o600); err != nil {
		t.Fatal(err)
	}
	out := captureStderr(t, func() {
		runMain(t, "-i", in, "-import", "example.com/test/pkg", "-o", filepath.Join(dir, "out.go"))
	})
	if out != "" {
		t.Errorf("stderr has %q", out)
	}
}

// TestPureOnlyFlag emits the pure-Go backend without an asm bundle.
func TestPureOnlyFlag(t *testing.T) {
	out := captureStdout(t, func() {
		runMain(t, "-i", arithWasm(t), "-import", "example.com/test/pkg", "-pure")
	})
	if !strings.Contains(out, "package wasm2go") {
		t.Fatalf("pure output missing package clause:\n%.200s", out)
	}
	if strings.Contains(out, "//go:build arm64") {
		t.Fatal("pure mode must not emit arch-tagged asm bodies")
	}
}
