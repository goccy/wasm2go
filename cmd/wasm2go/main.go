// Command wasm2go is the CLI front-end of the wasm2go transpiler.
//
// Usage:
//
//	wasm2go -i input.wasm -o out.go -pkg mypkg
//	wasm2go -i large.wasm -out-dir ./wmod -pkg wmod
//
// Single-file output (the default) is selected automatically for any
// wasm whose total function-body size fits in the internal multi-file
// threshold. Larger modules require -out-dir; the binary refuses to
// emit a single-file translation that would crush the Go compiler.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/goccy/wasm2go/transpile"
)

const multiFileThreshold = 1 << 20 // mirrors codegen.defaultMultiPackageThreshold

func main() {
	dump := flag.Bool("dump", false, "print a summary of the parsed module to stderr instead of generating Go")
	in := flag.String("i", "", "input wasm file (default: stdin)")
	out := flag.String("o", "", "output Go file (default: module.go in -out-dir, or stdout without -out-dir); single-file mode only")
	pkg := flag.String("pkg", "wasm2go", "Go package name to emit")
	importPath := flag.String("import", "", "Go import path the generated package will live at (default: that of the output directory in its module)")
	outDir := flag.String("out-dir", "", "output directory; required when the wasm exceeds the internal multi-file threshold")
	bulkExportPrefix := flag.String("bulk-export-prefix", "", "treat exports matching `<prefix><svc>_<mt>` as bulk-dispatch entries (one standalone Inv_<svc>_<mt> per match)")
	keepDeadFuncs := flag.Bool("keep-dead-funcs", false, "disable whole-function dead-code elimination (useful for diffing)")
	entryExports := flag.String("entry-exports", "", "comma-separated list of export names that are DCE roots; the literal value \"NONE\" means no export is a root; the fork child export __wasip1_posix_extension_fork_child is always a root")
	promotionReport := flag.String("promotion-report", "", "write the SSA memory-promotion report (JSON: per-function frame/rodata/slab classification) to this path, and a summary to stderr")
	memory64InstanceLimit := flag.Bool("memory64-instance-limit", false, "give each instance of a memory64 module a limit of its own (NewWithWASIReserve's reserveBytes, or the length of the memory handed in), with which its accesses are compared, and reserve only that much address space plus the guard")
	memory64Max := flag.Uint64("memory64-max", 0, "the most bytes a memory64 linear memory that declares no maximum, or one above 2^47 bytes, may grow to (0: 4 GiB); its accesses are compared with this limit")
	pureOnly := flag.Bool("pure", false, "emit the pure-Go backend only (no asm bundle, no arch build tags); the ABIInternal reference for benchmarking")
	dwarfLines := flag.Bool("dwarf-lines", false, "place the generated code on the lines of the source the wasm was compiled from, which its DWARF has (implies -pure)")
	outlineMin := flag.Int("outline", 0, "outline large loops into their own functions; the value is the minimum loop body size in SSA values (0 disables)")
	simdUnroll := flag.Int("simd-unroll", 0, "unroll eligible SIMD loops by this factor (2..8; 0 disables)")
	fuseLoops := flag.Bool("fuse-loops", false, "fuse whole countdown loops around fused SIMD regions into single asm splices")
	fuseLoopUnroll := flag.Int("fuse-loop-unroll", 0, "in-splice unroll factor for fused loops (2..8; 0 disables)")
	f16Table := flag.Bool("f16-table", false, "replace the reads of the module's f16->f32 lookup table (found from the module) with the conversion instruction; set it only for a module whose table holds the IEEE conversion whenever it is read")
	fastMath := flag.Bool("fast-math", false, "allow asm splices that trade wasm bit-exactness for native-style rounding (SDOT raw grouping, FMA, SMMLA pairing)")
	asmOverrides := flag.String("asm-overrides", "", "path of an assembly-override manifest: asm bodies the wasm's own project supplies for exported leaf functions (see docs/asm-overrides.md)")
	fuseDebug := flag.Bool("fuse-debug", false, "print SIMD fusion diagnostics (failed window trials and loop-upgrade rejections) to stderr")
	stepBudget := flag.Bool("step-budget", false, "have the generated code count its steps, so that the host can limit them, read them and interrupt the code (Module.SetStepLimit, Steps, Interrupt)")
	flag.Parse()

	var r io.Reader
	if *in == "" {
		r = bufio.NewReader(os.Stdin)
	} else {
		f, err := os.Open(*in)
		if err != nil {
			fail("open input: %v", err)
		}
		defer func() {
			if err := f.Close(); err != nil {
				fail("close input: %v", err)
			}
		}()
		r = bufio.NewReader(f)
	}

	parse := transpile.Parse
	if *dwarfLines {
		parse = transpile.ParseDWARF
	}
	mod, err := parse(r)
	if err != nil {
		fail("parse: %v", err)
	}

	if *dump {
		if err := printSummary(os.Stderr, mod); err != nil {
			fail("print summary: %v", err)
		}
		return
	}

	// Decide single-file vs multi-package based on the same threshold
	// codegen.Translate uses internally — so we can require -out-dir
	// up front when the user is about to land in multi-package mode.
	total := 0
	for i := range mod.Functions {
		total += len(mod.Functions[i].Body)
	}
	wantsMulti := total > multiFileThreshold

	opts := transpile.Options{
		Package:               *pkg,
		OutputImportPath:      *importPath,
		BulkExportPrefix:      *bulkExportPrefix,
		KeepDeadFuncs:         *keepDeadFuncs,
		EntryExports:          parseEntryExports(*entryExports),
		Memory64Max:           *memory64Max,
		Memory64InstanceLimit: *memory64InstanceLimit,
		PromotionReportPath:   *promotionReport,
		PureOnly:              *pureOnly,
		DWARFLines:            *dwarfLines,
		OutlineMinValues:      *outlineMin,
		SIMDUnroll:            *simdUnroll,
		FuseLoops:             *fuseLoops,
		FuseLoopUnroll:        *fuseLoopUnroll,
		F16Table:              *f16Table,
		FastMath:              *fastMath,
		AsmOverrides:          *asmOverrides,
		FuseDebug:             *fuseDebug,
		StepBudget:            *stepBudget,
	}

	if wantsMulti && *outDir == "" {
		fail("input wasm requires multi-package output (total %d bytes of function bodies > %d threshold); pass -out-dir", total, multiFileThreshold)
	}
	if *importPath == "" && (wantsMulti || *dwarfLines) {
		if opts.OutputImportPath, err = importPathOf(outputDir(*out, *outDir, wantsMulti)); err != nil {
			fail("-import is required: %v", err)
		}
	}
	var code bytes.Buffer
	res, err := transpile.Translate(&code, mod, opts)
	if err != nil {
		fail("translate: %v", err)
	}
	if err := writeOutput(*out, *outDir, wantsMulti, code.Bytes(), res); err != nil {
		fail("write output: %v", err)
	}
}

// outputDir returns the directory of the output that writeOutput writes with
// these arguments, "" for standard output.
func outputDir(out, outDir string, multi bool) string {
	if !multi && out != "" {
		return filepath.Dir(out)
	}
	return outDir
}

// importPathOf returns the import path that a package in dir has in the module
// that dir is in. dir need not exist yet.
func importPathOf(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	existing, parent := dir, filepath.Dir(dir)
	for existing != parent { // up to the root, which need not exist on Windows
		if _, err := os.Stat(existing); !errors.Is(err, fs.ErrNotExist) {
			break
		}
		existing, parent = parent, filepath.Dir(parent)
	}
	cmd := exec.Command("go", "list", "-m", "-json")
	cmd.Dir = existing
	cmd.Env = append(cmd.Environ(), "GOWORK=off") // in a workspace it lists every module
	out, err := cmd.Output()
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
		err = errors.New(strings.TrimSpace(string(exit.Stderr)))
	}
	if err != nil {
		return "", fmt.Errorf("go list -m in %s: %w", existing, err)
	}
	var mod struct{ Path, Dir string }
	if err := json.Unmarshal(out, &mod); err != nil {
		return "", err
	}
	if mod.Dir == "" {
		return "", fmt.Errorf("%s is not in a Go module", dir)
	}
	rel, err := filepath.Rel(mod.Dir, dir)
	if err != nil {
		return "", err
	}
	return path.Join(mod.Path, filepath.ToSlash(rel)), nil
}

// writeOutput writes the result of a translation: code to the file out, or to
// one in outDir, and the files of res beside it. The code of several packages
// (multi) is all in res. Without out and outDir, code goes to standard output
// and the files of res are left out.
func writeOutput(out, outDir string, multi bool, code []byte, res transpile.Result) error {
	dir, main := outputDir(out, outDir, multi), ""
	switch {
	case multi:
	case out != "":
		main = out
	case outDir != "":
		if err := os.MkdirAll(outDir, 0755); err != nil {
			return err
		}
		// Not named after the package: Go gives some endings of a file's name
		// a meaning (x_wasm.go, x_test.go).
		main = filepath.Join(outDir, "module.go")
	default:
		_, err := os.Stdout.Write(code)
		return err
	}
	if main != "" {
		if err := os.WriteFile(main, code, 0666); err != nil {
			return err
		}
	}
	// The code of one package has companions, too: the pure fallback, the
	// assembly, the files of a platform.
	for _, files := range []map[string][]byte{res.Files, res.Sidecars, res.AuxFiles} {
		for name, data := range files {
			p := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
				return err
			}
			if err := os.WriteFile(p, data, 0644); err != nil {
				return err
			}
		}
	}
	return nil
}

// parseEntryExports parses the -entry-exports flag into the
// Options.EntryExports slice. An empty string returns nil (every
// export is a root). The literal "NONE" returns a non-nil empty
// slice (no export is a root). Otherwise the value is split on commas
// with whitespace trimmed and empty fields dropped. The fork child
// export __wasip1_posix_extension_fork_child is a root in every case.
func parseEntryExports(v string) []string {
	if v == "" {
		return nil
	}
	if v == "NONE" {
		return []string{}
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func fail(format string, args ...any) {
	// fail() is a terminal sink: nothing reasonable can be done if the
	// error message itself fails to write, because we are about to
	// os.Exit and there is no other channel to surface a write error.
	// Check the error explicitly so the linter sees the awareness,
	// even though the only useful action is to keep exiting.
	if _, err := fmt.Fprintf(os.Stderr, "wasm2go: "+format+"\n", args...); err != nil {
		// stderr is broken; exit anyway.
		_ = err
	}
	os.Exit(1)
}

// errWriter wraps an io.Writer so a sequence of Fprintf calls can be
// emitted without a per-call error check; the first failure is kept
// and surfaced when the caller asks for it. Keeps printSummary
// readable while still propagating write errors instead of dropping
// them.
type errWriter struct {
	w   io.Writer
	err error
}

func (ew *errWriter) Fprintf(format string, args ...any) {
	if ew.err != nil {
		return
	}
	_, ew.err = fmt.Fprintf(ew.w, format, args...)
}

func printSummary(w io.Writer, m *transpile.Module) error {
	ew := &errWriter{w: w}
	ew.Fprintf("types:    %d\n", len(m.Types))
	ew.Fprintf("imports:  %d (funcs %d, tables %d, mems %d, globals %d)\n",
		len(m.Imports), m.NumImportedFuncs, m.NumImportedTables, m.NumImportedMems, m.NumImportedGlobals)
	ew.Fprintf("functions:%d (defined; total incl imports = %d)\n",
		len(m.Functions), uint32(len(m.Functions))+m.NumImportedFuncs)
	ew.Fprintf("tables:   %d (defined)\n", len(m.Tables))
	ew.Fprintf("memories: %d (defined)\n", len(m.Memories))
	for i, mem := range m.Memories {
		ew.Fprintf("  mem[%d]: min=%d pages (=%d MiB) max=%d hasMax=%v\n",
			i, mem.Limits.Min, mem.Limits.Min*64/1024, mem.Limits.Max, mem.Limits.HasMax)
	}
	ew.Fprintf("globals:  %d (defined)\n", len(m.Globals))
	ew.Fprintf("exports:  %d\n", len(m.Exports))
	for _, e := range m.Exports {
		kind := []string{"func", "table", "memory", "global", "tag"}[e.Kind]
		ew.Fprintf("  %s %q -> %d\n", kind, e.Name, e.Index)
	}
	ew.Fprintf("elements: %d segments\n", len(m.Elements))
	var elemTotal int
	for _, e := range m.Elements {
		elemTotal += len(e.FuncIdxs)
	}
	ew.Fprintf("  total entries: %d\n", elemTotal)
	ew.Fprintf("datas:    %d segments\n", len(m.Datas))
	var dataTotal int
	for _, d := range m.Datas {
		dataTotal += len(d.Bytes)
	}
	ew.Fprintf("  total bytes: %d\n", dataTotal)
	if m.Start != nil {
		ew.Fprintf("start:    func %d\n", *m.Start)
	}
	return ew.err
}
