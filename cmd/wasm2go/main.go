// Command wasm2go is the CLI front-end of the wasm2go transpiler.
//
// Usage:
//
//	wasm2go -i input.wasm -o out.go -pkg mypkg -import example.com/myproj/wmod
//	wasm2go -i large.wasm -out-dir ./wmod -pkg wmod -import example.com/myproj/wmod
//
// Single-file output (the default) is selected automatically for any
// wasm whose total function-body size fits in the internal multi-file
// threshold. Larger modules require -out-dir; the binary refuses to
// emit a single-file translation that would crush the Go compiler.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/goccy/wasm2go/internal/wasm"
	"github.com/goccy/wasm2go/transpile"
)

const multiFileThreshold = 1 << 20 // mirrors codegen.defaultMultiPackageThreshold

func main() {
	dump := flag.Bool("dump", false, "print a summary of the parsed module to stderr instead of generating Go")
	in := flag.String("i", "", "input wasm file (default: stdin)")
	out := flag.String("o", "", "output Go file (default: stdout); single-file mode only")
	pkg := flag.String("pkg", "wasm2go", "Go package name to emit")
	importPath := flag.String("import", "", "Go import path the generated package will live at (required)")
	outDir := flag.String("out-dir", "", "output directory for multi-package mode; required when the wasm exceeds the internal multi-file threshold")
	bulkExportPrefix := flag.String("bulk-export-prefix", "", "treat exports matching `<prefix><svc>_<mt>` as bulk-dispatch entries (one standalone Inv_<svc>_<mt> per match)")
	keepDeadFuncs := flag.Bool("keep-dead-funcs", false, "disable whole-function dead-code elimination (useful for diffing)")
	entryExports := flag.String("entry-exports", "", "comma-separated list of export names that are DCE roots; the literal value \"NONE\" means no export is a root; the fork child export __wasip1_posix_extension_fork_child is always a root")
	promotionReport := flag.String("promotion-report", "", "write the SSA memory-promotion report (JSON: per-function frame/rodata/slab classification) to this path")
	memory64InstanceLimit := flag.Bool("memory64-instance-limit", false, "give each instance of a memory64 module a limit of its own (NewWithWASIReserve's reserveBytes, or the length of the memory handed in), with which its accesses are compared, and reserve only that much address space plus the guard")
	memory64Max := flag.Uint64("memory64-max", 0, "the most bytes a memory64 linear memory that declares no maximum may grow to (0: 4 GiB); its accesses are compared with this limit")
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
	directAsm := flag.String("direct-asm", "", "comma-separated function names (FnN / outlined FnNlH) to emit via the direct-asm backend instead of the gc-listing transform; unsupported functions fall back per function")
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

	parse := wasm.Parse
	if *dwarfLines {
		parse = wasm.ParseDWARF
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

	if *importPath == "" {
		fail("-import is required (Go import path of the generated package)")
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
		DirectAsmFuncs:        splitCommaList(*directAsm),
		StepBudget:            *stepBudget,
	}

	if wantsMulti {
		if *outDir == "" {
			fail("input wasm requires multi-package output (total %d bytes of function bodies > %d threshold); pass -out-dir", total, multiFileThreshold)
		}
		res, err := transpile.Translate(io.Discard, mod, opts)
		if err != nil {
			fail("translate: %v", err)
		}
		for relPath, data := range res.Files {
			outPath := filepath.Join(*outDir, relPath)
			if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
				fail("mkdir %s: %v", outPath, err)
			}
			if err := os.WriteFile(outPath, data, 0644); err != nil {
				fail("write %s: %v", outPath, err)
			}
		}
		for name, data := range res.Sidecars {
			outPath := filepath.Join(*outDir, name)
			if err := os.WriteFile(outPath, data, 0644); err != nil {
				fail("write sidecar %s: %v", outPath, err)
			}
		}
		return
	}

	var w io.Writer
	var outDirForSidecars string
	if *out == "" {
		bw := bufio.NewWriter(os.Stdout)
		defer func() {
			if err := bw.Flush(); err != nil {
				fail("flush stdout: %v", err)
			}
		}()
		w = bw
	} else {
		f, err := os.Create(*out)
		if err != nil {
			fail("create output: %v", err)
		}
		defer func() {
			if err := f.Close(); err != nil {
				fail("close output: %v", err)
			}
		}()
		bw := bufio.NewWriter(f)
		defer func() {
			if err := bw.Flush(); err != nil {
				fail("flush output: %v", err)
			}
		}()
		w = bw
		outDirForSidecars = filepath.Dir(*out)
	}

	res, err := transpile.Translate(w, mod, opts)
	if err != nil {
		fail("translate: %v", err)
	}
	if outDirForSidecars != "" {
		// Single-file mode still carries companion files (the pure
		// fallback + gcasm bundle) in res.Files.
		for name, data := range res.Files {
			p := filepath.Join(outDirForSidecars, name)
			if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
				fail("mkdir for %s: %v", p, err)
			}
			if err := os.WriteFile(p, data, 0644); err != nil {
				fail("write %s: %v", p, err)
			}
		}
		for name, data := range res.Sidecars {
			p := filepath.Join(outDirForSidecars, name)
			if err := os.WriteFile(p, data, 0644); err != nil {
				fail("write sidecar %s: %v", p, err)
			}
		}
		for name, data := range res.AuxFiles {
			p := filepath.Join(outDirForSidecars, name)
			if err := os.WriteFile(p, data, 0644); err != nil {
				fail("write aux file %s: %v", p, err)
			}
		}
	}
}

// splitCommaList splits a comma-separated flag value into trimmed,
// non-empty entries; "" yields nil.
func splitCommaList(v string) []string {
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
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

func printSummary(w io.Writer, m *wasm.Module) error {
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
		kind := []string{"func", "table", "memory", "global"}[e.Kind]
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
