// Package transpile is the public library API of the wasm2go transpiler:
// parse a WebAssembly binary and translate it to standalone Go source.
//
// It is the importable counterpart of the `wasm2go` command. External
// tools that need to drive translation programmatically (for example a
// code generator that emits Go bindings over a transpiled module) call
// Translate directly instead of shelling out to the CLI.
//
// Usage:
//
//	m, err := transpile.Parse(bytes.NewReader(wasmBytes))
//	if err != nil { ... }
//	res, err := transpile.Translate(out, m, transpile.Options{
//		Package:          "genwasm",
//		OutputImportPath: "example.com/myproj/internal/genwasm",
//	})
//
// The SSA pipeline, data sidecar layout, native wasip1 implementation,
// and (for large modules) the multi-package + linkname-split layout
// are auto-derived from the input and have no caller-visible knobs.
package transpile

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"sort"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/defect"
	"github.com/goccy/wasm2go/internal/gcasm"
	"github.com/goccy/wasm2go/internal/lower"
	"github.com/goccy/wasm2go/internal/wasm"
)

// Module is a parsed WebAssembly module — an opaque handle produced by
// Parse and consumed by Translate.
type Module = wasm.Module

// Options configures Translate. Package is required, and for some modules
// OutputImportPath; the fields are described in the field
// documentation on the type. See the package doc above for the list
// of behaviors wasm2go auto-derives — none of them are configurable.
type Options = codegen.Options

// Result holds the auxiliary outputs of Translate:
//
//   - Sidecars: data files (e.g. the data.bin //go:embed blob).
//   - Files: in multi-package mode, the relative-path → contents map of
//     every generated Go file; nil in single-file mode.
//   - AuxFiles: extra Go-source files that must land next to the main
//     output: the shared-image runtime and, for a module that imports
//     WASI, the per-platform companions of the WASI runtime
//     (wasip1_native_posix.go, wasip1_native_other.go and the
//     wasip1_hostnumbers_* tables).
//   - Notes: what the caller should know of a translation that succeeded,
//     such as an option that had no effect.
type Result = codegen.Result

// Parse decodes a WebAssembly binary module from r.
func Parse(r io.Reader) (m *Module, err error) {
	defer defect.Recover(&err)
	return wasm.Parse(r)
}

// ParseDWARF is Parse for a module that is translated with
// Options.DWARFLines: it keeps the debugging information of the module.
func ParseDWARF(r io.Reader) (m *Module, err error) {
	defer defect.Recover(&err)
	return wasm.ParseDWARF(r)
}

// Translate emits Go source for module m. When the wasm fits the
// single-file budget, source is written to w and Result.Files is nil.
// When the wasm exceeds the budget, w is unused and Result.Files
// holds the relative-path → bytes for the multi-package layout. It
// is the library entry point that the wasm2go command itself wraps.
// It does not change m, which several goroutines may translate at once.
//
// The amd64 fast path is the gcasm backend: the pure-Go bodies are
// compiled by the host Go toolchain at GENERATION time, the -S
// listings are captured and mechanically transformed into ABI0 .s
// (see internal/gcasm). Functions the transform cannot register-map
// keep their pure bodies per-function. Every non-amd64 GOARCH builds
// the pure code.
func Translate(w io.Writer, m *Module, opts Options) (Result, error) {
	var mainBuf bytes.Buffer
	res, err := translate(&mainBuf, m, opts)
	if err != nil {
		return res, err
	}
	_, err = w.Write(mainBuf.Bytes())
	return res, err
}

func translate(mainBuf *bytes.Buffer, m *Module, opts Options) (res Result, err error) {
	defer defect.Recover(&err)
	// The translation marks in the module which tables and tags it shares with
	// others, so it works on a module of its own.
	own := *m
	own.Imports, own.Tables, own.Tags = slices.Clone(m.Imports), slices.Clone(m.Tables), slices.Clone(m.Tags)
	m = &own
	defer lower.Forget(m)
	opts.PureOnly = opts.PureOnly || opts.DWARFLines
	// Assembly overrides: validate the project's manifest against the
	// module up front, and pin its exports out of line before lowering.
	var ovr *gcasm.AsmOverrides
	if opts.AsmOverrides != "" {
		if ovr, err = gcasm.LoadAsmOverrides(opts.AsmOverrides, m); err != nil {
			return Result{}, err
		}
		names := make([]string, 0, len(ovr.Functions))
		for name := range ovr.Functions {
			names = append(names, name)
		}
		sort.Strings(names)
		opts.NoInlineExports = append(append([]string(nil), opts.NoInlineExports...), names...)
	}
	if res, err = codegen.Translate(mainBuf, m, opts); err != nil {
		return res, err
	}

	// PureOnly: the pure bodies were emitted untagged, so they compile
	// on every GOARCH and no asm bundle is wanted. This is the
	// ABIInternal reference backend for benchmarking.
	if opts.PureOnly {
		return res, addSourceLines(res.Files, opts.OutputImportPath, res.Lines)
	}

	// gcasm backend.
	treeIn := map[string][]byte{}
	for name, data := range res.Sidecars {
		treeIn[name] = data
	}
	for name, data := range res.Files {
		treeIn[name] = data
	}
	// The auxiliary files are part of the package: the main file calls into
	// them (the per-platform companions of the wasi host), so the capture
	// build needs them to compile.
	for name, data := range res.AuxFiles {
		treeIn[name] = data
	}
	if ovr != nil {
		// A function that the loop of the recorded tail calls may call starts
		// with what the translator put there (see codegen's tailPrologue).
		reached := lower.TailCallsOf(m).Reached
		for _, o := range ovr.Functions {
			if reached[o.FuncIdx-m.NumImportedFuncs] {
				res.GoBodies[o.FuncIdx] = true
			}
		}
	}
	gcasmFiles, stats, err := gcasm.Build(m, mainBuf.Bytes(), treeIn, opts.OutputImportPath, res.FusedSimd, gcasm.Config{
		AsmOverrides: ovr,
		GoBodies:     res.GoBodies,
		VectorAsm:    res.VectorAsm,
	})
	if err != nil {
		return res, fmt.Errorf("gcasm backend: %w", err)
	}
	res.Notes = append(res.Notes, stats.Notes...)
	if res.Files == nil {
		res.Files = map[string][]byte{}
	}
	for name, data := range gcasmFiles {
		if data == nil {
			delete(res.Files, name)
			continue
		}
		res.Files[name] = data
	}
	return res, nil
}

// Transpile is the one-shot convenience wrapper that runs Parse followed
// by Translate, returning the same Result Translate would. It is the
// path most callers want when they have the wasm bytes in hand and do
// not need to inspect the parsed Module.
func Transpile(r io.Reader, w io.Writer, opts Options) (Result, error) {
	parse := Parse
	if opts.DWARFLines {
		parse = ParseDWARF
	}
	m, err := parse(r)
	if err != nil {
		return Result{}, err
	}
	return Translate(w, m, opts)
}

// SetMultiPackageThreshold overrides the auto-multi-package decision
// threshold to b bytes for the rest of the current process; a positive b
// is also the byte budget of each package (64 KiB of wasm function bodies
// otherwise). Pass 0 to always select the multi-package + linkname-split
// layout regardless of wasm size; pass -1 to restore the defaults. The
// returned closure restores the previous value and should be invoked via
// defer:
//
//	defer transpile.SetMultiPackageThreshold(0)()
//
// //
// Most callers should not touch this. The override is supported for diagnostics,
// build-time memory tuning, and exercising the multi-package path on
// small fixtures in tests.
func SetMultiPackageThreshold(b int) func() {
	return codegen.SetMultiPackageThreshold(b)
}
