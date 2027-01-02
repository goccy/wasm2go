// Package codegen translates a parsed wasm Module into a single Go source
// file printed via go/format.
package codegen

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"math"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/goccy/wasm2go/internal/asmhost"
	"github.com/goccy/wasm2go/internal/codegen/sharedimage"
	"github.com/goccy/wasm2go/internal/defect"
	"github.com/goccy/wasm2go/internal/lower"
	"github.com/goccy/wasm2go/internal/simdfuse"
	"github.com/goccy/wasm2go/internal/ssa"
	"github.com/goccy/wasm2go/internal/ssa/pass"
	"github.com/goccy/wasm2go/internal/vecasm"
	"github.com/goccy/wasm2go/internal/wasm"
)

// defaultMultiPackageThreshold is the total wasm-function-body byte
// budget above which Translate switches from single-file to multi-
// package + linkname-split output. Modules below the threshold are
// emitted as a single Go file; modules above the threshold take the
// multi-package layout, in packages of defaultPackageBytes.
const defaultMultiPackageThreshold = 1 << 20 // 1 MiB

// defaultPackageBytes is the wasm-function-body byte budget of one package
// of the multi-package layout. A package's size is what bounds the memory
// gc takes to compile it, and every package must build on a machine of
// modest memory, 32-bit hosts included, whose pure-Go build costs the
// most: at 64 KiB a package compiled for 386 in at most about 0.75 GB in
// measurements, where a single 200 KiB function took about 0.9 GB.
const defaultPackageBytes = 64 << 10 // 64 KiB

// packageBytes is the byte budget of one package: the override when it is
// positive (SetMultiPackageThreshold), defaultPackageBytes otherwise.
func (o *Options) packageBytes() int {
	if b := o.thresholdOverride(); b > 0 {
		return b
	}
	return defaultPackageBytes
}

// multiPackageThresholdOverride lets callers override the auto-derived
// threshold above which Translate switches to the multi-package +
// linkname-split layout, and when positive, the byte budget of each
// package too. -1 means "unset; use the defaults". Most callers should
// not touch this — but for diagnostics, build-time
// memory tuning, and exercising the multi-package path on small
// fixtures in tests, the override is a supported escape hatch.
//
// Modify via SetMultiPackageThreshold.
var multiPackageThresholdOverride = -1

// currentMultiPackageThreshold resolves the active byte budget: the
// override when set, the production default otherwise.
func (o *Options) currentMultiPackageThreshold() int {
	if b := o.thresholdOverride(); b >= 0 {
		return b
	}
	return defaultMultiPackageThreshold
}

// thresholdOverride is the override for a translation with the options o:
// their own, or that of the process.
func (o *Options) thresholdOverride() int {
	if o.multiPackageThreshold != nil {
		return *o.multiPackageThreshold
	}
	return multiPackageThresholdOverride
}

// WithMultiPackageThreshold returns opts for translations with the threshold b,
// as SetMultiPackageThreshold sets it for those of the whole process: tests
// that run at the same time translate with different ones.
func WithMultiPackageThreshold(opts Options, b int) Options {
	opts.multiPackageThreshold = &b
	return opts
}

// SetMultiPackageThreshold overrides the auto-multi-package decision
// threshold to b bytes for the rest of the current process; a positive b
// is also the byte budget of each package, which defaultPackageBytes is
// otherwise. Pass 0 to always select the multi-package + linkname-split
// layout regardless of wasm size; pass -1 to restore the defaults. The
// returned closure restores the previous value and should be invoked via
// defer:
//
//	defer codegen.SetMultiPackageThreshold(0)()
//
// Most callers should not touch this. The override is supported for diagnostics, build-time memory
// tuning, and exercising the multi-package path on small fixtures in
// tests.
func SetMultiPackageThreshold(b int) func() {
	prev := multiPackageThresholdOverride
	multiPackageThresholdOverride = b
	return func() { multiPackageThresholdOverride = prev }
}

// Options controls code generation.
//
// Several previously-public knobs (DataSidecar, MultiPackage,
// MultiPackageBaseImport, MultiPackageChunkBytes, LinknameSplit,
// NativeWASI, UseSSA, PerExportDispatch) are now auto-derived:
//
//   - SSA lowering, the data sidecar layout, and native wasip1 are
//     always on. They are the only supported configuration; if SSA
//     cannot lower a function, Translate fails with a clear error
//     identifying the function index and the offending opcode.
//   - Multi-package + linkname-split is selected automatically when
//     the sum of wasm function-body bytes exceeds the internal 1 MiB
//     threshold; below that threshold a single Go file is emitted.
//   - Per-export dispatch is auto-on whenever BulkExportPrefix is set
//     (no remaining caller wanted the consolidated InvokeExport
//     switch — that form is gone).
type Options struct {
	// Package is the Go package name to emit. Required.
	Package string
	// OutputImportPath is the Go import path the generated package
	// lives at — e.g. "example.com/myproj/internal/wasm". Required in
	// the auto-multi-package layout, whose sub-packages (<path>/base,
	// <path>/p0, <path>/p1, ...) import each other, and with DWARFLines,
	// whose output has the names of its own files. Otherwise nothing in
	// the output depends on it.
	OutputImportPath string
	// BulkExportPrefix opts a subset of exports into a compact
	// dispatch shape. Exports whose names match `<prefix><svc>_<mt>`
	// (svc and mt decimal integers) are emitted as standalone
	// `Inv_<svc>_<mt>` functions so the Go linker can prune unused
	// ones. Exports that do not match the prefix get the usual
	// per-export method. An empty prefix disables bulk dispatch.
	BulkExportPrefix string
	// EntryExports narrows the export root set for whole-function
	// dead-code elimination.
	//
	//   - nil: every export is a DCE root.
	//   - empty slice (non-nil, length 0): no export is a root; only
	//     start + table-installed functions + reachable calls survive.
	//   - non-empty: only the named exports are roots (others may
	//     still survive via the table or transitive calls).
	//
	// The fork child export, __wasip1_posix_extension_fork_child of type
	// () -> i32 in a module that imports the wasi runtime and has a linear
	// memory, is a root either way.
	//
	// A non-nil list also limits the per-export wrappers to the named
	// exports and the fork child export; bulk-dispatch exports are not
	// affected. An exported global the list names gets an accessor that
	// returns its value, and a table, a tag or an unshared memory one that
	// returns what an instance that imports it takes.
	EntryExports []string
	// Memory64Max is the most bytes a memory64 linear memory that declares
	// no maximum, or one above 2^47 bytes, may grow to; 0 is 4 GiB. Rounded
	// up to whole wasm pages.
	// A memory64 memory lives at the head of a reservation of address
	// space as long as its limit (this, or its declared maximum) plus a
	// guard region, and the generated code compares its addresses with
	// the limit as a constant; memory.grow past it fails. A memory whose
	// declared minimum exceeds its limit is not translated.
	Memory64Max uint64
	// Memory64InstanceLimit gives every instance of a memory64 module a
	// limit of its own, its maxMem: the generated code compares memory64
	// addresses with it (a load per check) instead of with the module's
	// limit as a constant, and each instance's reservation is only as long
	// as its own limit plus the guard. The limit is the reserveBytes of
	// NewWithWASIReserve (0, or more than the module's limit, gives the
	// module's limit; less than the memory's minimum gives the minimum),
	// the length of the memory handed to NewWithMemory or
	// NewFromSnapshot, and the module's limit otherwise. memory.grow past
	// it fails. Without it, every instance reserves the module's limit
	// plus the guard, whatever it grows to. No effect on a wasm32 memory,
	// whose accesses are not compared.
	Memory64InstanceLimit bool
	// StepBudget has the generated code count its steps, so that the
	// host can limit them (SetStepLimit), read them (Steps) and stop the
	// code from any goroutine (Interrupt): a deterministic measure of the
	// work done, enforced from outside, in place of a timer. A step is a
	// pass through a place every loop of a function goes through, a call,
	// or 64 bytes or table entries that a bulk instruction writes (see
	// steps.go.txt). The count lives in a local variable of the
	// running function and is tested in loops and where functions start;
	// when it is off, nothing of it is emitted. Not available with
	// FuseLoops, whose loops are emitted without the Go code that takes the
	// steps; a function an AsmOverrides body replaces takes none.
	StepBudget bool
	// KeepDeadFuncs disables whole-function dead-code elimination.
	// Useful for diffing / debugging.
	KeepDeadFuncs bool
	// PromotionReportPath, when non-empty, writes the SSA memory-
	// promotion report (JSON: per-function frame/rodata/slab
	// classification) to this path, and a summary to stderr.
	PromotionReportPath string
	// PureOnly emits the pure-Go backend only: function bodies are
	// written without a build constraint (so they compile on every
	// host) and the caller (transpile.Translate) skips the
	// gcasm asm bundle entirely. The result is ABIInternal everywhere —
	// slower to compile / heavier on tooling for large modules, but the
	// reference backend for benchmarking codegen quality without the
	// gcasm ABI0 marshalling.
	PureOnly bool

	// DWARFLines gives the statements of the translated functions the line
	// numbers of the source the wasm was compiled from, which its DWARF has:
	// in the traces of a panic, in a profile and in a debugger. The module
	// must have been read with ParseDWARF. It costs speed: it implies
	// PureOnly, and no memory accesses and no SIMD instructions of several
	// statements are merged, so SIMDUnroll, FuseLoops and F16Table have no
	// effect.
	DWARFLines bool

	// OutlineMinValues enables outlining of large loops into their own
	// functions and sets the minimum loop body size (in SSA values)
	// worth extracting. 0 disables outlining. Modules whose hot
	// functions exceed gc's pattern-matching appetite (kernel-library-sized)
	// want a low threshold like 100; small modules gain nothing.
	OutlineMinValues int
	// SIMDUnroll unrolls eligible SIMD loops by this factor before
	// scalarization, with exact trip routing. 0 disables.
	SIMDUnroll int
	// FuseLoops fuses whole countdown loops around fused SIMD regions
	// into single asm splices; FuseLoopUnroll adds an in-splice unroll
	// lane by that factor (0 = no in-splice unroll).
	FuseLoops      bool
	FuseLoopUnroll int
	// F16Table opts in to the f16-table-keyed rewrites, which replace
	// the reads of a module's f16->f32 lookup table with the conversion
	// instruction. They give the conversion, not what the table holds
	// when it is read, so they are right only if the table holds the
	// IEEE conversion whenever it is read: setting F16Table states that
	// the module keeps it so (ggml's table, which its init fills once,
	// for instance). The translator finds the table (the data image
	// holding the IEEE map, or the range an init loop of the module
	// writes whole), but it cannot know what the memory holds when the
	// module runs, so it never assumes it.
	F16Table bool
	// FastMath opts asm splice synthesis out of wasm bit-exactness:
	// SDOT lane grouping without the TBL permutation, fused
	// multiply-adds, dual accumulators, and the SMMLA tile kernel for
	// paired q8_0 rows. The output no longer matches the wasm program
	// bit for bit (like a native build vs the wasm), so integrators
	// gate it and validate with token-level equivalence instead of
	// byte-equality probes.
	FastMath bool
	// AsmOverrides is the path of an assembly-override manifest: asm
	// bodies the project that produced the wasm supplies for exported
	// leaf functions, wrapped by the asm bundle in a fixed ABI and
	// dispatched on CPU features (see docs/asm-overrides.md). Empty
	// disables the mechanism. The transpiler never inspects what a body
	// computes; it validates the manifest against the module.
	AsmOverrides string
	// NoInlineExports lists exported functions that must stay out of
	// line: the asm bundle replaces their bodies (assembly overrides), and
	// an inlined copy would leave that replacement unreachable. The
	// transpile package fills it from the manifest.
	NoInlineExports []string
	// FuseDebug prints SIMD fusion diagnostics to stderr: failed
	// window-trial refusals and loop-upgrade rejections, tagged by
	// the refusing check. Diagnosis only; no effect on output.
	FuseDebug bool
	// multiPackageThreshold is set by WithMultiPackageThreshold.
	multiPackageThreshold *int
}

// Result returns auxiliary outputs from Translate beyond the main Go source.
type Result struct {
	// Sidecars maps base filenames (e.g. "data0.bin") to raw byte contents.
	// Populated when Options.DataSidecar is true.
	Sidecars map[string][]byte
	// Files maps relative output path → contents. Populated only when
	// Options.MultiPackage is true; otherwise nil. The caller writes each
	// entry to <outDir>/<key>.
	Files map[string][]byte
	// AuxFiles maps relative output path → raw Go source that must be
	// written alongside the main output but NOT routed through //go:embed
	// (unlike Sidecars). The WASI runtime uses this for the per-platform
	// wasip1_native_*.go companions whose //go:build tags are load-bearing.
	AuxFiles map[string][]byte
	// Lines has, with Options.DWARFLines, the source line of each statement
	// of the translated functions, in the order of PositionedStmts, by the
	// function's name after the directory of its package (fn1, p0/Fn1). The
	// files do not have them yet: the caller adds them once nothing changes
	// the files any more.
	Lines map[string][]SourceLine
	// FusedLoops maps synthetic fused-LOOP helper names to their loop
	// descriptors.
	FusedLoops map[string]*simdfuse.Loop
	// FusedSimd maps synthetic fused-SIMD helper names to their region
	// descriptors, for the gcasm backend to synthesize inline bodies
	// from. Nil when the scalarizer fused nothing. See internal/simdfuse.
	FusedSimd map[string]*simdfuse.Tree
	// Outlined maps chunk dir ("" single-package) to the names of loop
	// functions extracted there (see internal/ssa/outline.go). The asm
	// bundle keeps their pure-Go bodies on every GOARCH.
	Outlined map[string][]string
	// OutlinedSigs maps each extracted function name to its signature,
	// letting the asm bundle transform its body like a translated
	// function.
	OutlinedSigs map[string]OutlinedSig
	// GoBodies has the indexes of the functions that call one with several
	// results, of those that use references, and of those in a cycle of tail
	// calls: the asm bundle keeps their Go bodies on every GOARCH. So it does
	// for leavesOfTables without loops and vectors, as a table has Go values,
	// whose calls pass arguments in registers: assembly would only add a
	// wrapper, which puts them on the stack.
	GoBodies map[uint32]bool
	// VectorAsm has the assembly of functions that compute with vectors, by GOARCH
	// and index.
	VectorAsm map[string]map[uint32]*vecasm.Func
}

// Translate parses helpers, walks the module, and emits Go source for
// module m. When the wasm module's function-body total fits in the
// internal single-file budget, source is written to w and Result.Files
// is nil. When the budget is exceeded, w is unused and
// Result.Files holds the multi-package chain (relative path → bytes)
// the caller must write to disk under the directory that maps to
// opts.OutputImportPath.
//
// Required options: opts.Package, and opts.OutputImportPath as its
// comment says. Any other configuration (SSA, sidecar layout, native
// wasip1, multi-package, linkname-split, per-export dispatch) is
// auto-derived.
//
// EntryExports narrows the whole-function DCE root set; see the
// Options.EntryExports doc comment for the empty-slice vs nil
// distinction.
func Translate(w io.Writer, m *wasm.Module, opts Options) (Result, error) {
	if opts.Package == "" {
		return Result{}, fmt.Errorf("wasm2go: Options.Package is required")
	}
	fuseDebugEnabled.Store(opts.FuseDebug)
	lower.SetNoInlineExports(m, opts.NoInlineExports)
	// Auto-derive the multi-package decision from the total wasm
	// function-body byte size. Anything strictly above the threshold
	// goes through the multi-package + linkname-split layout; anything
	// at or below the threshold is a single Go file. The boundary is
	// internal (no public knob) — callers control output shape only
	// through the import path and BulkExportPrefix.
	totalBodyBytes := 0
	for i := range m.Functions {
		totalBodyBytes += len(m.Functions[i].Body)
	}
	threshold := opts.currentMultiPackageThreshold()
	autoMultiPackage := totalBodyBytes > threshold
	if opts.OutputImportPath == "" && (autoMultiPackage || opts.DWARFLines) {
		return Result{}, fmt.Errorf("wasm2go: Options.OutputImportPath is required for an output of several packages and with DWARFLines")
	}

	t := &translator{
		mod:          m,
		opts:         opts,
		fset:         token.NewFileSet(),
		imports:      map[string]string{},
		helpers:      map[string]bool{},
		sidecars:     map[string][]byte{},
		vectorAsm:    map[string]map[uint32]*vecasm.Func{},
		operations:   map[operationKey]*ssa.Func{},
		multiPackage: autoMultiPackage,
	}
	if err := validateMemory64Limit(m, opts); err != nil {
		return Result{}, err
	}
	for i, tab := range m.Tables {
		if tab.Limits.Is64 && tab.Limits.Min >= math.MaxUint32 { // see the helper tableIndex
			return Result{}, fmt.Errorf("wasm2go: table %d: a minimum of %d elements is not supported", m.NumImportedTables+uint32(i), tab.Limits.Min)
		}
	}
	t.collectImportModules()
	if t.wasmImportsWasi() && len(m.MemorySpace()) == 0 {
		// The WASI implementation works on the memory of the guest. One
		// without a memory gets an empty one, which no address is in.
		m.Memories = []wasm.MemoryType{{Limits: wasm.Limits{HasMax: true}}}
	}
	if opts.StepBudget && opts.FuseLoops {
		return Result{}, fmt.Errorf("wasm2go: StepBudget cannot be combined with FuseLoops: its loops are emitted without the code that takes the steps")
	}
	if err := t.setUpLines(); err != nil {
		return Result{}, err
	}
	// Assembly overrides: their bodies read the linear-memory base and
	// size through the probe's offsets and trap through the SIMD
	// out-of-bounds helper, so both must exist even in a module that
	// has no SIMD (the SIMD path emits them anyway).
	if opts.AsmOverrides != "" && len(m.MemorySpace()) > 0 {
		t.helpers["gcasmMemProbe"] = true
		t.helpers["wasm_trap_simd_oob"] = true
	}
	// SSA pipeline is always on; an unsupported wasm feature is a hard
	// error from Translate (the legacy direct-opcode compiler is gone).
	if opts.PromotionReportPath != "" {
		t.memMetrics = ssa.NewMemMetrics()
	}
	// In multi-package mode Go code outside the output that imports `base`
	// expects the trivial identity helpers (base.I32 / base.I64 /
	// base.F32 / base.F64) to exist so its `_ = base.I32` keep-alive
	// reference resolves. Single-package mode only emits helpers that
	// the bytecode actually triggers, so we don't need to force them
	// there.
	if autoMultiPackage {
		t.helpers["i32"] = true
		t.helpers["i64"] = true
		t.helpers["f32"] = true
		t.helpers["f64"] = true
	}

	// Asm always-on needs the wasm-trap panic helpers
	// available because the inline div/rem/trunc emit short-circuits to
	// them on the trap path. Without these, the asm fails to link
	// (·wasm_trap_div_zero(SB) etc. resolve to nothing) — or worse,
	// silently nil-derefs instead of panicking with the spec message.
	// Register them up front; emitHelpers filters out unused ones.
	t.helpers["wasm_trap_div_zero"] = true
	t.helpers["wasm_trap_int_overflow"] = true
	t.helpers["wasm_trap_invalid_conv"] = true
	// wasm_trap_unreachable is referenced by fn bodies emitted AFTER
	// emitHelpers runs (the pure fallback render), so lazy helperRef
	// registration is too late — pre-register like the others.
	t.helpers["wasm_trap_unreachable"] = true
	// wasm_trap_memory_oob is the CALL target of gcasmTrapMemoryOOB,
	// which every package of an asm bundle defines.
	t.helpers["wasm_trap_memory_oob"] = true

	t.useLateSegmentHelpers()

	// accessMemory is the host-facing synchronised window into linear
	// memory (out-of-band writers like go-python's interrupter use it;
	// nothing in the generated code calls it). Pull it whenever the
	// module has a memory so the API is uniformly available.
	if len(m.MemorySpace()) > 0 {
		t.helpers["accessMemory"] = true
		// stopAgents ends the waits of the agents when the WASI host's
		// instance ends.
		t.helpers["stopAgents"] = true
		// onAgentEnd tells the WASI host of each agent that ends.
		t.helpers["onAgentEnd"] = true
		// A shared memory may have agents the host runs: more instances of
		// the module on it, which the host joins to the first.
		if t.memoryIsShared() {
			t.helpers["JoinAgent"] = true
			t.helpers["WaitNotify"] = true
			t.helpers["Notify"] = true
			t.helpers["EndAgents"] = true
		}
		// The host waits for the threads that the code started.
		if t.startsThreads() {
			t.helpers["ThreadsWait"] = true
		}
		// The constructors and the export entry points reference these from
		// the main package, which multi-package output renders after base's
		// helper set is fixed.
		t.helpers["initLinearMemory"] = true
		t.helpers["adoptCallerMemory"] = true
		t.helpers["memoryAccessTrap"] = true
		t.helpers["setPanicOnFault"] = true
		// The Module struct's memMu field needs "sync" — register it
		// HERE, not only in emitModuleStruct: the multi-package path
		// snapshots base's import set after emitHelpers but BEFORE
		// emitModuleStruct runs, so a use() from inside the struct
		// emitter is too late for base/base.go.
		t.use("sync")
	}

	// Compute the call graph once and thread it through reachability
	// + multi-package planning. The bytecode scan is the same for all
	// three consumers; running it three times wastes a substantial
	// fraction of Translate's wall time on large modules.
	callees, err := buildCallGraph(m)
	if err != nil {
		return Result{}, fmt.Errorf("call graph: %w", err)
	}
	t.callees = callees
	t.goBodies = leavesOfTables(m, callees)

	// Whole-function dead-code elimination: compute which functions are
	// reachable from the module's entry points, so the dead ones (a
	// C++→wasm build leaves thousands) are never emitted.
	if !opts.KeepDeadFuncs {
		// EntryExports narrows the export root set for DCE. A nil
		// slice means "every export is a root"; an explicit empty
		// slice means "no export is a root" (only start + table +
		// transitively reachable calls).
		var entryExports map[string]bool
		if opts.EntryExports != nil {
			entryExports = map[string]bool{}
			for _, name := range opts.EntryExports {
				entryExports[name] = true
			}
		}
		reachable, err := computeReachableFuncs(m, entryExports, t.callees)
		if err != nil {
			return Result{}, fmt.Errorf("reachability analysis: %w", err)
		}
		t.reachable = reachable
	}
	for _, imp := range m.Imports {
		if err := importModuleError(imp); err != nil {
			return Result{}, err
		}
	}
	if err := t.findImports(); err != nil {
		return Result{}, err
	}
	if err := t.findFuncrefs(); err != nil {
		return Result{}, err
	}

	// The operand-slot count the Module's exception state needs. Zero when
	// the module declares no tags, which also switches the whole EH
	// machinery off.
	t.excSlots = lower.ExceptionSlots(m)
	if t.excSlots > 0 {
		// Which functions can leave an exception pending — the set the
		// lowering consults to decide where a post-call check is needed. It
		// depends on the tables that others can change (see findImports).
		abs := map[uint32][]uint32{}
		for i, cs := range callees {
			idx := m.NumImportedFuncs + uint32(i)
			out := make([]uint32, 0, len(cs))
			for _, c := range cs {
				out = append(out, m.NumImportedFuncs+c)
			}
			abs[idx] = out
		}
		ts, err := lower.ComputeThrowSet(m, abs, t.others())
		if err != nil {
			return Result{}, fmt.Errorf("throw analysis: %w", err)
		}
		t.throwSet = ts
	}
	t.nameImports()
	for _, imp := range m.Imports {
		if imp.Kind == wasm.ImportFunc && !importHandledInternally(imp) && servedByWASI(imp.Module) &&
			!wasiStubsMethodTakes(t.importMethodName(imp), m.Types[imp.TypeIdx]) {
			hint := ""
			if m.Memory64() {
				hint = "; the wasi imports of a memory64 module have either all the wasm32 signatures or all the memory64 ones"
			}
			return Result{}, fmt.Errorf("import %s.%s: the wasi runtime has no function of this name and type%s", imp.Module, imp.Name, hint)
		}
	}
	// GrowMemory and ReleaseMemory (see emitExportWrappers) call these
	// helpers, and the helpers are emitted before the wrappers are built.
	if len(m.MemorySpace()) > 0 {
		t.useHelper(t.memoryGrowHelper())
		t.useHelper("releaseMemory")
	}

	// BulkExportPrefix with zero matches is almost always a typo;
	// surface a warning so the caller can fix it instead of silently
	// getting back the per-export wrapper for every export.
	if opts.BulkExportPrefix != "" {
		any := false
		for _, exp := range m.Exports {
			if exp.Kind != wasm.ExportFunc {
				continue
			}
			if _, _, ok := parseBulkExportName(exp.Name, opts.BulkExportPrefix); ok {
				any = true
				break
			}
		}
		if !any {
			fmt.Fprintf(os.Stderr, "wasm2go: BulkExportPrefix %q matched zero exports\n", opts.BulkExportPrefix)
		}
	}

	if t.multiPackage {
		// Linkname-split is the only multi-package variant emitted in
		// auto-derived mode — it is what lets the partitioner bin-pack
		// on byte budget alone without paying for the call-graph DAG
		// constraint.
		return t.translateLinknameMulti()
	}

	out := &ast.File{Name: newID(opts.Package)}

	// Type & value decls.
	out.Decls = append(out.Decls, t.emitImportInterfaces()...)
	out.Decls = append(out.Decls, t.emitModuleStruct())
	// Native wasi impl (only when -native-wasi is set and the wasm
	// imports wasi_snapshot_preview1). NewWASI() must be declared
	// before emitNewFuncs so the simple-form New() wrapper can refer
	// to it.
	wasiDecls, wasiImports, err := t.emitWasip1Native()
	if err != nil {
		return Result{}, err
	}
	out.Decls = append(out.Decls, wasiDecls...)
	for _, p := range wasiImports {
		t.use(p)
	}
	newFuncs, err := t.emitNewFuncs()
	if err != nil {
		return Result{}, err
	}
	out.Decls = append(out.Decls, newFuncs...)
	// Element-segment init helpers chunked out of New() to keep its SSA
	// bitmap below the Go compiler's NewBulk limit.
	out.Decls = append(out.Decls, t.elemInitChunks...)

	// Function bodies. Any per-function SSA failure is surfaced as a
	// hard error here — there is no legacy fallback. The error message
	// already carries the function index + failing opcode.
	bodyDecls, err := t.emitDefinedFunctions()
	if err != nil {
		return Result{}, err
	}
	out.Decls = append(out.Decls, nameInBodies(bodyDecls)...)
	out.Decls = append(out.Decls, bodyDecls...)
	out.Decls = append(out.Decls, t.emitTailLoops()...)
	operations, err := t.emitOperations()
	if err != nil {
		return Result{}, err
	}
	out.Decls = append(out.Decls, operations...)

	// Package-level constant table for large memory offsets.
	// Single-package mode uses currentChunk == 0 (its zero value); the
	// table groups every large constant the body functions emitted.
	// See useLargeConst for why this routes through a runtime-loaded
	// slot instead of an inline literal.
	if decl := t.emitLargeConstsDecl(t.currentChunk); decl != nil {
		out.Decls = append(out.Decls, decl)
	}

	// Export wrappers.
	exports, exportDecls, err := t.emitExportWrappers()
	if err != nil {
		return Result{}, err
	}
	out.Decls = append(out.Decls, exportDecls...)

	refFuncs, err := t.emitRefFuncs()
	if err != nil {
		return Result{}, err
	}
	out.Decls = append(out.Decls, refFuncs...)

	// Helpers (only those that were used).
	helpers, err := t.emitHelpers()
	if err != nil {
		return Result{}, err
	}
	out.Decls = append(out.Decls, helpers...)

	// Globals save/restore — see emitGlobalsSnapshot; NewFromSnapshot calls it.
	globalsSnap, err := t.emitGlobalsSnapshot()
	if err != nil {
		return Result{}, err
	}
	out.Decls = append(out.Decls, globalsSnap...)

	// //go:embed declarations for data sidecars (if any).
	out.Decls = append(out.Decls, t.emitSidecarDecls()...)
	t.nameExports(exports, out.Decls)
	t.resolveImportNames(out.Decls)

	// Final imports.
	if len(t.imports) > 0 {
		paths := make([]string, 0, len(t.imports))
		for p := range t.imports {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		gd := &ast.GenDecl{Tok: token.IMPORT}
		for _, p := range paths {
			spec := &ast.ImportSpec{
				Path: &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote(p)},
			}
			if alias := t.imports[p]; alias != "" {
				spec.Name = newID(alias)
			}
			gd.Specs = append(gd.Specs, spec)
		}
		// Kept only where it is used (renderFile).
		gd.Specs = append(gd.Specs, bodyUnsafeImport("_"+bodyUnsafe))
		out.Decls = append([]ast.Decl{gd}, out.Decls...)
	}

	// Render the Go source into a buffer first so the asm-bundle
	// post-process can split it into a shared file (written to w)
	// and a fallback `<pkg>_pure.go` file (in Result.Files, under
	// pureFallbackTag).
	var goBuf bytes.Buffer
	if err := writeOutputFile(&goBuf, t.fset, out); err != nil {
		return Result{}, err
	}
	if err := t.reportMemMetrics(); err != nil {
		return Result{}, err
	}
	shared, err := t.emitSharedImage(opts.Package)
	if err != nil {
		return Result{}, err
	}
	platform, err := t.emitWasip1Platform(opts.Package)
	if err != nil {
		return Result{}, err
	}
	steps, err := t.stepsRuntime(opts.Package)
	if err != nil {
		return Result{}, err
	}
	linked, err := t.linkedMemoryRuntime(opts.Package)
	if err != nil {
		return Result{}, err
	}
	tags, err := t.linkedTagsRuntime(opts.Package)
	if err != nil {
		return Result{}, err
	}
	for _, aux := range []map[string][]byte{shared, platform, steps, linked, tags} {
		for name, content := range aux {
			if t.auxFiles == nil {
				t.auxFiles = map[string][]byte{}
			}
			t.auxFiles[name] = content
		}
	}
	res, err := finalizeSinglePkgWithAsm(m, opts, w, goBuf.Bytes(), t.sidecars, t.auxFiles)
	if err != nil {
		return res, err
	}
	if err := t.appendSimdHelperFiles(res.Files); err != nil {
		return Result{}, err
	}
	if err := t.appendLinearMemoryFiles(res.Files); err != nil {
		return Result{}, err
	}
	res.FusedSimd = t.FusedTrees()
	res.FusedLoops = t.FusedLoops()
	res.Outlined = t.outlinedByChunk
	res.OutlinedSigs = t.outlinedSigs
	res.GoBodies = t.goBodies
	res.VectorAsm = t.vectorAsm
	res.Lines = t.lines
	if err := t.warnUnverifiedF16Tables(); err != nil {
		return Result{}, err
	}
	return res, nil
}

// emitGlobalsSnapshot emits SaveGlobals/RestoreGlobals over the module's
// MUTABLE globals. They belong to the package that holds the Module struct,
// because they are the only code that can see the gN fields.
//
// Globals live outside linear memory, so an image of an initialized instance's
// memory is not by itself enough to reconstruct that instance: the guest's TLS
// base and stack pointer are globals, and a Module built fresh would have them
// at their declared init values (typically zero) with the memory saying
// otherwise. These two carry them across. Immutable globals are skipped — they
// cannot have moved, and the fresh Module already has them right — and so are
// imported ones, for which the fresh Module asks the host.
func (t *translator) emitGlobalsSnapshot() ([]ast.Decl, error) {
	if len(t.mod.MemorySpace()) == 0 {
		return nil, nil // no memory, no image, nobody to snapshot for
	}
	type gl struct {
		field string
		typ   wasm.ValType
	}
	var gs []gl
	for i, g := range t.mod.Globals {
		if !g.Type.Mutable {
			continue
		}
		gs = append(gs, gl{
			field: t.fieldName(fmt.Sprintf("g%d", int(t.mod.NumImportedGlobals)+i)),
			typ:   g.Type.Type,
		})
	}

	save := &strings.Builder{}
	restore := &strings.Builder{}
	needMath := false
	words := 0
	for _, g := range gs {
		i := words
		words++
		switch g.typ {
		case wasm.ValI32:
			fmt.Fprintf(save, "\tg[%d] = uint64(uint32(m.%s))\n", i, g.field)
			fmt.Fprintf(restore, "\tm.%s = int32(uint32(g[%d]))\n", g.field, i)
		case wasm.ValI64:
			fmt.Fprintf(save, "\tg[%d] = uint64(m.%s)\n", i, g.field)
			fmt.Fprintf(restore, "\tm.%s = int64(g[%d])\n", g.field, i)
		case wasm.ValF32:
			needMath = true
			fmt.Fprintf(save, "\tg[%d] = uint64(math.Float32bits(m.%s))\n", i, g.field)
			fmt.Fprintf(restore, "\tm.%s = math.Float32frombits(uint32(g[%d]))\n", g.field, i)
		case wasm.ValF64:
			needMath = true
			fmt.Fprintf(save, "\tg[%d] = math.Float64bits(m.%s)\n", i, g.field)
			fmt.Fprintf(restore, "\tm.%s = math.Float64frombits(g[%d])\n", g.field, i)
		case wasm.ValV128:
			words++
			fmt.Fprintf(save, "\tg[%d], g[%d] = m.%s[0], m.%s[1]\n", i, i+1, g.field, g.field)
			fmt.Fprintf(restore, "\tm.%s = [2]uint64{g[%d], g[%d]}\n", g.field, i, i+1)
		default:
			// A reference-typed global cannot be snapshotted as a scalar; it
			// also cannot survive a process boundary. Leave it to the fresh
			// Module's own initializer.
			fmt.Fprintf(save, "\t// g%d: reference type, not snapshottable\n", i)
		}
	}
	if needMath {
		t.use("math")
	}

	saveName, restoreName := "saveGlobals", "restoreGlobals"
	if t.multiPackage {
		saveName, restoreName = "SaveGlobals", "RestoreGlobals"
	}
	src := fmt.Sprintf(`package p

%s

// %s returns the module's mutable globals, in a form that can be handed back
// to %s. It is how a snapshot of an instance captures the state that does not
// live in linear memory.
func %s(m *Module) []uint64 {
	g := make([]uint64, %d)
%s	return g
}

// %s puts a snapshot's globals back. A snapshot from a different module (or a
// different build of the same one) has a different global count; rather than
// index out of bounds, take what fits and leave the rest at their declared
// initializers.
func %s(m *Module, g []uint64) {
	if len(g) != %d {
		return
	}
%s}
`,
		mathImport(needMath),
		saveName, restoreName, saveName, words, save.String(),
		restoreName, restoreName, words, restore.String())

	f, err := parser.ParseFile(t.fset, "globals_snapshot.go", src, parser.ParseComments)
	if err != nil {
		return nil, fmt.Errorf("wasm2go: emitting the globals snapshot: %w", err)
	}
	var decls []ast.Decl
	for _, d := range f.Decls {
		if _, ok := d.(*ast.FuncDecl); ok {
			decls = append(decls, d)
		}
	}
	return decls, nil
}

// mathImport is the import block emitGlobalsSnapshot's synthetic file needs to
// parse; the decls are then lifted out and the import is registered on the real
// file through t.use.
func mathImport(need bool) string {
	if need {
		return `import "math"`
	}
	return ""
}

// emitSharedImage renders the copy-on-write shared-memory-image runtime into
// the package that holds the Module struct. It reads three of that struct's
// fields, and their names differ between single- and multi-package output
// (multi-package exports them), so the source is a template rather than a
// fixed file. A module with no linear memory has nothing to share.
func (t *translator) emitSharedImage(pkg string) (map[string][]byte, error) {
	if len(t.mod.MemorySpace()) == 0 {
		return nil, nil
	}
	saveGlobals := "saveGlobals"
	if t.multiPackage {
		saveGlobals = "SaveGlobals"
	}
	runtimeFile := ""
	if t.wasmImportsWasi() {
		runtimeFile = "runtimeFile"
	}
	files, err := sharedimage.Files(sharedimage.Names{
		Pkg:         pkg,
		RuntimeFile: runtimeFile,
		Module:      "Module",
		Memory:      t.fieldName("memory"),
		MemSize:     t.fieldName("memSize"),
		MemMu:       t.fieldName("memMu"),
		MemShared:   t.fieldName("memShared"),
		DataEnd:     t.fieldName("dataEnd"),
		SaveGlobals: saveGlobals,
	})
	if err != nil {
		return nil, err
	}
	for name, src := range files {
		if files[name], err = runtimeSource(src); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	return files, nil
}

// finalizeSinglePkgWithAsm is the asm-always-on tail of single-package
// Translate. It splits the Go source produced by the translator into
// a shared file (Module struct, helpers, exports, ...) — written to
// the caller's w — and a `<pkg>_pure.go` file holding the function
// bodies for the hosts that build no assembly. The asm bundle goes
// into Result.Files. On asm-target GOARCHs the pure file is dormant
// and the asm bodies in `<pkg>/amd64.s` (and arm64.s) take over.
func finalizeSinglePkgWithAsm(m *wasm.Module, opts Options, w io.Writer, goSrc []byte, sidecars map[string][]byte, auxFiles map[string][]byte) (Result, error) {
	shared, fallbacks, err := splitForAsm(goSrc, opts.Package, pureFallbackTag(m, opts))
	if err != nil {
		return Result{}, fmt.Errorf("asm-bundle split: %w", err)
	}
	if _, err := w.Write(shared); err != nil {
		return Result{}, err
	}
	// The gcasm backend (transpile.Translate) captures these pure bodies
	// and emits the per-arch asm that replaces them; codegen produces the
	// shared file (to w) and the `<pkg>_pure.go` fallback only.
	files := map[string][]byte{}
	for i, fallback := range fallbacks {
		files[pureFileName(opts.Package+"_pure.go", i)] = fallback
	}
	return Result{
		Files:    files,
		Sidecars: sidecars,
		AuxFiles: auxFiles,
	}, nil
}

// pureFallbackTag returns the `//go:build` directive for the pure
// function-body files: the asm-dormancy gate normally, empty (compile
// everywhere) in PureOnly mode where no asm bundle will exist.
func pureFallbackTag(m *wasm.Module, opts Options) string {
	if opts.PureOnly {
		return ""
	}
	return "//go:build " + asmhost.GoConstraint(m)
}

// emitSidecarDecls returns //go:embed var decls for each registered sidecar.
func (t *translator) emitSidecarDecls() []ast.Decl {
	if len(t.sidecars) == 0 {
		return nil
	}
	t.imports["embed"] = "_"
	names := make([]string, 0, len(t.sidecars))
	for n := range t.sidecars {
		names = append(names, n)
	}
	sort.Strings(names)
	var decls []ast.Decl
	for _, name := range names {
		varName := "wasm2goData_" + sanitizeFilename(name)
		spec := &ast.ValueSpec{
			Names: []*ast.Ident{newID(varName)},
			Type:  &ast.ArrayType{Elt: newID("byte")},
		}
		gd := &ast.GenDecl{
			Tok:   token.VAR,
			Specs: []ast.Spec{spec},
			Doc: &ast.CommentGroup{List: []*ast.Comment{
				{Text: "//go:embed " + name},
			}},
		}
		decls = append(decls, gd)
	}
	return decls
}

func sanitizeFilename(s string) string {
	out := []byte(s)
	for i, c := range out {
		if c != '_' && (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
			out[i] = '_'
		}
	}
	return string(out)
}

// Sentinel values for translator.currentChunk in multi-package mode. Numbered
// chunk files use their index (0..N-1); these two negative sentinels name the
// packages that are not numbered chunks. In single-package mode currentChunk is
// unused and stays at its zero value.
const (
	// chunkMain is the root package — the module's top-level .go file that
	// callers import (the one carrying the public API and Module type).
	chunkMain = -1
	// chunkBase is the shared base package that holds the common runtime types
	// (base.Module, base.WasmExc, the import interfaces) the numbered chunks and
	// main all reference.
	chunkBase = -2
)

// translator carries codegen state for one module.
type translator struct {
	mod  *wasm.Module
	opts Options
	fset *token.FileSet

	// With Options.DWARFLines (see stmtlines.go), and nil without: the
	// module's line numbers, those of the statements of each function
	// (Result.Lines), and where in the code section the instruction is that
	// a statement of the current function is for.
	lineTable   lineTable
	lines       map[string][]SourceLine
	stmtOffsets map[ast.Stmt]uint32

	// f16TablesOK caches per-base verification of module-resident
	// f16->f32 tables (see hasIEEEF16TableAt / the gather rewrite).
	f16TablesOK map[uint32]bool
	// runtimeTables holds the store intervals of detected init loops
	// (nil until the first f16TableOK query triggers the scan); a
	// gather base covered by one verifies without any assertion.
	runtimeTables []initStoreRegion
	// f16Announced dedups the auto-detection log line per base.
	f16Announced map[uint32]bool

	// pendingOutlined holds loops extracted from the function being
	// compiled, emitted as sibling decls in the same chunk.
	pendingOutlined []ssa.OutlinedFunc
	// outlinedByChunk records extracted-function names per chunk dir
	// ("" single-package) so the asm bundle can register them as
	// pure-Go fallbacks on the asm GOARCHs.
	outlinedByChunk map[string][]string
	// curOutlineFunc is the wasm index of the function currently in
	// compileBodyViaSSA (chunk lookup for the extraction bookkeeping).
	curOutlineFunc uint32
	// outlinedSigs collects extraction signatures for Result.OutlinedSigs.
	outlinedSigs map[string]OutlinedSig
	// goBodies collects Result.GoBodies, and vectorAsm Result.VectorAsm.
	goBodies  map[uint32]bool
	vectorAsm map[string]map[uint32]*vecasm.Func
	// operations has the functions for single operations, and operationOrder their
	// keys as they were made (see operations.go).
	operations     map[operationKey]*ssa.Func
	operationOrder []operationKey

	// multiPackage records the auto-derived decision to emit the
	// chunked, linkname-split layout. Set in Translate based on the
	// total wasm function-body byte size; chunk packages, helper
	// methods, base/main split and forward declarations all branch on
	// this flag (previously opts.MultiPackage).
	multiPackage bool

	// callees caches the direct-call adjacency produced by
	// buildCallGraph. Computed once per Translate call so the multi-
	// package planner and the reachability analysis don't each pay
	// the bytecode-scan cost.
	callees [][]uint32

	// importedModules: distinct wasm import-module names in the order
	// collectImportModules defines. The constructor parameter order and the
	// Module struct's import-field layout derive from this.
	importedModules []string
	importNames     importNames
	// importedGlobals has the imported globals that the module uses, by their
	// indexes: the host gives only those.
	importedGlobals map[uint32]importedGlobal
	// funcrefsLeave and funcrefsEnter tell whether others than an instance can
	// get a funcref from it, and whether they can give it one.
	funcrefsLeave, funcrefsEnter bool

	// imports: stdlib import paths used by generated code, mapped to alias
	// (empty alias = none). Add via use().
	imports map[string]string
	// helpers: helper names that have been requested. Filled by codegen during
	// function-body emission and resolved at the end.
	helpers map[string]bool

	// usesWasmExc is set when the module emits a wasm `throw` (panic with a
	// wasmExc) or a try/catch: the wasmExc type declaration must then be
	// pulled into the output even if no func helper is used.
	usesWasmExc bool
	// usesSimd is set when any simd_* helper is referenced; it pulls the
	// whole-file SIMD helper set (simd_scalar.go + per-arch asm) into the
	// output tree. See appendSimdHelperFiles.
	usesSimd bool
	// fusedShapes interns the fused SIMD regions the scalarizer
	// creates; see simd_fuse.go and internal/simdfuse.
	fusedShapes *fusedShapeState
	fusedLoops  *fusedLoopState
	// segPlacements caches passiveSegmentPlacements' result (nil until
	// first use; empty map = scanned, nothing found).
	segPlacements map[int]int64
	// excSlots is the operand-slot count the module's exception state
	// needs (lower.ExceptionSlots), or 0 when the module has no EH (the
	// state fields are then omitted entirely). See emitModuleStruct.
	excSlots int
	// throwSet answers "can a call to this function leave an exception
	// pending?" for the EH lowering. Nil when the module has no tags.
	throwSet *lower.ThrowSet

	// helpersFile is parsed lazily by emitHelpers.
	helpersFile *ast.File

	// passiveLocs maps original data-segment index → its span in the data.bin
	// blob, for passive segments only (dataSegs views are sliced from these).
	passiveLocs map[int]blobSpan

	// sidecars maps sidecar filename → bytes (populated when DataSidecar is true).
	sidecars map[string][]byte

	// auxFiles maps additional Go source filename → bytes that must be
	// written alongside the main output without going through //go:embed.
	// Populated for example by the WASI runtime to drop per-platform
	// build-tagged companions next to the generated package.
	auxFiles map[string][]byte

	// elemInitChunks holds the helper FuncDecls that emitNewFunc factors out
	// of the element-segment population loop and of the data-segment copies,
	// and InstallDataSegments, which runs the latter. They get appended at
	// top level alongside the rest of the function decls.
	elemInitChunks []ast.Decl

	// Multi-package state. plan != nil iff opts.MultiPackage is true.
	// currentChunk is the chunk being emitted: chunkMain, chunkBase, or a
	// numbered chunk index (0..N-1).
	plan         *MultiPackagePlan
	currentChunk int

	// linknameForwards records, per caller chunk, every funcIdx the caller
	// references that is owned by a different chunk. The forward-decl
	// emitter consumes this map to produce //go:linkname directives and
	// header-only func decls at the top of each chunk file. Populated by
	// funcRef() during body emission; only used when opts.LinknameSplit
	// is true. Key: caller chunk index (-1 = main); inner key: funcIdx;
	// value: target chunk index.
	linknameForwards map[int]map[uint32]int

	// chunkExtraDecls carries decls that need to live in a specific chunk's
	// file even though they're produced by main-package emission (e.g.
	// InvokeExportShard_K, InitElemSeg_K_*). Used only in linkname-split
	// mode. Key: target chunk index.
	chunkExtraDecls map[int][]ast.Decl

	// linknameSymbolForwards records, per caller chunk, a set of arbitrary
	// (localName -> targetChunk) entries for symbols that aren't a
	// funcIdx-keyed function (e.g. InvokeExportShard_K). Drives a separate
	// emission path because the target name is fixed by us, not derived
	// from a wasm function index. Local + target name are identical; only
	// the target chunk differs.
	linknameSymbolForwards map[int]map[string]linknameSymbol

	// largeConsts records, per emitted file, the unique large memory-
	// offset constants used in load/store instructions. Storing them in
	// a package-level `var _consts = [...]uintptr{...}` table ([...]uint64
	// if need be, see emitLargeConstsDecl) moves the
	// values out of the per-function literal pool (which the ARM64
	// assembler can fail to reach inside very large transpiled
	// functions). Each access then becomes
	// `unsafe.Add(m.M, _consts[<idx>])` — the table lookup is a global
	// memory load that the Go compiler cannot fold back into the LDR's
	// immediate, forcing register-offset addressing with effectively
	// unlimited range.
	//
	// Key: file index. -1 == single-package main file; -2 == base file;
	// 0..N-1 == chunk indices in the linkname-split layout.
	largeConsts map[int]*constTable

	// memMetrics accumulates the memory-promotion observability
	// data: every SSA-lowered function's load/store classification is
	// folded in here, then reported once codegen finishes. nil if
	// Options.PromotionReportPath asks for no report.
	memMetrics *ssa.MemMetrics

	// reachable is the whole-function dead-code-elimination result:
	// keyed by LOCAL (defined-relative) function index, true iff that
	// function is reachable from an entry point. nil ⇒ keep every
	// function (KeepDeadFuncs, or no module parsed yet).
	reachable map[uint32]bool
}

// funcReachable reports whether the function at the given global index
// should be emitted. Imported functions and the "keep all" case
// (reachable == nil) always return true.
func (t *translator) funcReachable(funcIdx uint32) bool {
	if t.reachable == nil {
		return true
	}
	if funcIdx < t.mod.NumImportedFuncs {
		return true
	}
	return t.reachable[funcIdx-t.mod.NumImportedFuncs]
}

// linknameSymbol describes a named symbol forwarded via //go:linkname (one
// that's not a plain wasm function — e.g. an InvokeExportShard or
// InitElemSeg helper). The localName matches the target name; the signature
// is captured up-front so the forward-decl emitter doesn't have to reach
// back into module state.
type linknameSymbol struct {
	targetChunk int
	signature   *ast.FuncType
}

// fieldName returns the Module struct field name. Single-package mode keeps
// names lowercase (package-private). Multi-package mode capitalizes them so
// chunk packages and main can reference fields on `*base.Module`.
func (t *translator) fieldName(s string) string {
	if t.multiPackage {
		return capitalize(s)
	}
	return s
}

// fieldRef returns `m.<field>`.
func (t *translator) fieldRef(field string) ast.Expr {
	return &ast.SelectorExpr{X: newID("m"), Sel: newID(t.fieldName(field))}
}

// importFieldRef returns `m.<field>` of the field that holds the host's
// implementation of the import module mod.
func (t *translator) importFieldRef(mod string) ast.Expr {
	return &ast.SelectorExpr{X: newID("m"), Sel: t.importNames.fields[mod]}
}

// baseRef returns the AST reference to name, a declaration of the package
// that holds the Module: `name` in single-pkg and in base, `base.name` in
// multi-pkg outside base (chunks and the main package).
func (t *translator) baseRef(name string) ast.Expr {
	if t.multiPackage && t.currentChunk != chunkBase {
		return &ast.SelectorExpr{X: newID("base"), Sel: newID(name)}
	}
	return newID(name)
}

// moduleType returns the AST expression for `*Module`.
func (t *translator) moduleType() ast.Expr {
	return &ast.StarExpr{X: t.moduleTypeName()}
}

// moduleTypeName returns the AST node for the bare Module type (no `*`),
// suitable for composite literals like `&Module{...}`.
func (t *translator) moduleTypeName() ast.Expr {
	return t.baseRef("Module")
}

// importIfaceTypeRef returns the AST type reference for an import-module
// interface (e.g. `EnvImports` in single-pkg, `base.EnvImports` in
// multi-pkg outside base).
func (t *translator) importIfaceTypeRef(mod string) ast.Expr {
	return t.baseRef(t.importIfaceName(mod))
}

// funcName returns the bare function name for a wasm function index. In
// multi-package mode the name is exported (capitalized) so it crosses
// package boundaries; in single-package mode it stays lowercase.
func (t *translator) funcName(funcIdx uint32) string {
	if t.multiPackage {
		return fmt.Sprintf("Fn%d", funcIdx)
	}
	return fmt.Sprintf("fn%d", funcIdx)
}

// importMethodName returns the method name for a wasm import. Always
// capitalized so the interface remains satisfiable from outside the
// generated package (callers in another package implementing the host
// imports). C++ mangled names starting with `_` (e.g. `_ZN4absl...`) get
// an `X` prefix added by capitalize().
func (t *translator) importMethodName(imp wasm.Import) string {
	return t.importNames.methods[t.importKey(imp)]
}

// importMethodStem returns the method name for a wasm import, before other
// imports of the module that have the same one are looked at (nameImports).
func (t *translator) importMethodStem(imp wasm.Import) string {
	name := capitalize(MangleID(imp.Name))
	// A memory64 module's imports normally take the widened wasip1 ABI
	// (an address or a size is an i64), so they bind to the *64 variants
	// in the wasip1 shim, whose methods without the suffix keep their
	// signatures for wasm32 modules. A memory64 module whose imports keep
	// the wasm32 signatures binds to the latter (wasiWideABI).
	// wasip1_posix_extension's imports are the same shim's (see
	// servingModule).
	if servedByWASI(imp.Module) && t.mod.Memory64() && t.wasiWideABI() {
		name += "64"
	}
	return name
}

// importIfaceName returns the Go type name for the interface that represents
// an imported wasm module (one per distinct import-module name). Capitalized
// for the same reason as importMethodName.
func (t *translator) importIfaceName(modName string) string {
	return t.importNames.ifaces[modName]
}

// capitalize ensures the identifier is exported (starts with [A-Z]). For
// names starting with [a-z], the first letter is uppercased. For names
// starting with `_` or a digit (e.g. C++ mangled `_ZN4absl...`), prepend
// `X` so the result is a legal Go exported identifier.
func capitalize(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	if r[0] >= 'a' && r[0] <= 'z' {
		r[0] = r[0] - 'a' + 'A'
		return string(r)
	}
	if r[0] >= 'A' && r[0] <= 'Z' {
		return s
	}
	return "X" + s
}

// wasmExcTypeExpr returns the type-name expression for the wasmExc exception
// struct. Single-package output keeps it unexported (`wasmExc`). Multi-package
// output puts the type in `base` and exports it as `WasmExc`, so non-base chunks
// reference `base.WasmExc` and base itself (currentChunk == chunkBase) uses the bare
// exported name. Keep in sync with the type-decl capitalization in emitHelpers
// and the helper-body rewrite (both switch to WasmExc when multiPackage).
func (t *translator) wasmExcTypeExpr() ast.Expr {
	if t.multiPackage {
		if t.currentChunk == chunkBase {
			return newID("WasmExc")
		}
		return &ast.SelectorExpr{X: newID("base"), Sel: newID("WasmExc")}
	}
	return newID("wasmExc")
}

// threadPoolTypeExpr names the wasi-threads pool type, mirroring
// wasmExcTypeExpr: exported and homed in `base` under multi-package output.
func (t *translator) threadPoolTypeExpr() ast.Expr {
	if t.multiPackage {
		if t.currentChunk == chunkBase {
			return newID("ThreadPool")
		}
		return &ast.SelectorExpr{X: newID("base"), Sel: newID("ThreadPool")}
	}
	return newID("threadPool")
}

// helperRef returns the AST expression that names a helper function. In
// multi-package mode helpers live in `base` so non-base callers prefix:
// `base.Subg`. In base itself (currentChunk == chunkBase) and in single-package
// mode, the bare uppercase name is used.
func (t *translator) helperRef(name string) ast.Expr {
	if t.multiPackage {
		up := capitalize(name)
		if t.currentChunk == chunkBase {
			return newID(up)
		}
		return &ast.SelectorExpr{X: newID("base"), Sel: newID(up)}
	}
	return newID(name)
}

// importCall returns `m.<modField>.<MethodName>(args...)`, the call of a
// function import through its host interface, or the call of the runtime
// helper that serves an import handled internally. The funcrefs in args and in
// the results are as others than the instance have them (see leave).
func (t *translator) importCall(imp wasm.Import, args []ast.Expr) ast.Expr {
	// wasi-threads: thread-spawn is not a host call at all — a wasm thread is
	// a goroutine, so it lowers to the threadSpawn helper, which starts the
	// guest's own wasi_thread_start on one. Keeping it out of the host
	// interface means an embedder gets threads without implementing anything.
	if importHandledInternally(imp) {
		helper := t.internalImportHelper(imp)
		t.useHelper(helper)
		if t.opts.StepBudget && t.startsThreads() {
			m := &ast.CallExpr{Fun: t.helperRef("stepsThread"), Args: args[:1:1]}
			args = append([]ast.Expr{m}, args[1:]...)
		}
		return &ast.CallExpr{Fun: t.helperRef(helper), Args: args}
	}
	return &ast.CallExpr{
		Fun: &ast.SelectorExpr{
			X:   t.importFieldRef(servingModule(imp.Module)),
			Sel: newID(t.importMethodName(imp)),
		},
		Args: args,
	}
}

// internalImportHelper returns the runtime helper that serves imp, an
// import handled internally (see importHandledInternally). A thread-spawn
// whose start_arg is an i64 (a memory64 module's linear-memory pointer)
// routes to the i64-arg helper twin, which reads the threadStart64 field
// the Module struct then declares (threadStartArg64).
func (t *translator) internalImportHelper(imp wasm.Import) string {
	if threadSpawnArg64(t.mod.Types[imp.TypeIdx]) {
		return "threadSpawn_m64"
	}
	return "threadSpawn"
}

// callFunc returns the call of the function at the given function index
// with the given arguments (the module first): the import's host method for
// an imported function, the defined function otherwise.
func (t *translator) callFunc(funcIdx uint32, args []ast.Expr) ast.Expr {
	if imp, ok := t.mod.FuncImport(funcIdx); ok {
		return t.importCall(imp, args)
	}
	return &ast.CallExpr{Fun: t.funcRef(funcIdx), Args: args}
}

// funcRef returns the AST expression that names a defined-function call
// target, qualified by chunk package if needed. In LinknameSplit mode,
// cross-chunk calls are emitted as bare names — the chunk-file assembler
// later adds //go:linkname forward declarations registered by this call.
// For an imported function it is a function literal of the import's type
// that calls the import.
func (t *translator) funcRef(funcIdx uint32) ast.Expr {
	if imp, ok := t.mod.FuncImport(funcIdx); ok {
		ft := t.mod.Types[imp.TypeIdx]
		args := []ast.Expr{newID("m")}
		for i, typ := range ft.Params {
			args = append(args, t.leave(newID(fmt.Sprintf("l%d", i)), typ))
		}
		body := returnCall(t.importCall(imp, args), ft, nil, t.enter)
		if t.tailNodes() != nil {
			body = append([]ast.Stmt{t.setTailCall(0)}, body...) // see tailPrologue
		}
		return &ast.FuncLit{Type: t.funcSignature(ft, true), Body: &ast.BlockStmt{List: body}}
	}
	if !t.multiPackage || t.plan == nil {
		return newID(t.funcName(funcIdx))
	}
	targetChunk, ok := t.plan.FuncToChunk[funcIdx]
	if !ok {
		// Unknown — bare name (will fail later if real problem, but most
		// likely a cross-cutting helper.)
		return newID(t.funcName(funcIdx))
	}
	if targetChunk == t.currentChunk {
		return newID(t.funcName(funcIdx))
	}
	// Multi-package mode is always linkname-split in the new layout —
	// register the forward declaration and emit a bare call so the
	// chunk-file assembler can attach the //go:linkname directive.
	t.registerLinknameForward(t.currentChunk, funcIdx, targetChunk)
	return newID(t.funcName(funcIdx))
}

// registerLinknameForward records that callerChunk needs a //go:linkname
// forward declaration for funcIdx (owned by targetChunk). Caller chunk
// indices: 0..N for chunks, chunkMain for main, chunkBase for base (base never
// references chunk functions directly so calls with callerChunk==chunkBase are
// an error path
// surfaced at emit time).
func (t *translator) registerLinknameForward(callerChunk int, funcIdx uint32, targetChunk int) {
	if t.linknameForwards == nil {
		t.linknameForwards = map[int]map[uint32]int{}
	}
	if t.linknameForwards[callerChunk] == nil {
		t.linknameForwards[callerChunk] = map[uint32]int{}
	}
	t.linknameForwards[callerChunk][funcIdx] = targetChunk
}

// The smallest constants that an access reads from the package-level _consts
// table instead of spelling them.
//
// On arm64, gc makes one instruction of two neighbouring loads or stores and
// gives it their offset from the start of the memory, whatever its size. The
// assembler adds an offset of up to 24 bits with two instructions; beyond
// that it takes the offset from its constant pool, but fails for some pairs
// (FLDPD, FLDPS, FSTPD, FSTPS, LDPSW): "constant is not in pool". Go 1.25,
// 1.26 and 1.27 do so. A constant that comes from memory is never part of the
// instruction.
const (
	// constAddrThreshold is that of an address that is a constant as a whole.
	constAddrThreshold uint64 = 1 << 24

	// largeConstThreshold is that of an offset from a run-time address, and
	// of any other constant. gc can know a run-time address (it is 20000000
	// where `p == 20000000` holds) and adds the offset to it, so that no
	// bound of the offset is one of the sum. With small offsets only, few
	// sums reach 24 bits; pass.HideKnownAddresses keeps those from gc that it
	// finds.
	largeConstThreshold uint64 = 4096
)

// useLargeConst registers a constant memory offset for the current
// file's _consts table and returns the table index. Same value used
// twice returns the same index so the table stays compact. The
// "file" the constant is scoped to is identified by t.currentChunk:
// chunk index ≥ 0 in the linkname-split layout, -1 == main, -2 ==
// base. Single-package mode never sets currentChunk so it stays at
// the zero value, which is also fine — only one file emits.
func (t *translator) useLargeConst(value uint64) int {
	if t.largeConsts == nil {
		t.largeConsts = map[int]*constTable{}
	}
	file := t.currentChunk
	tbl := t.largeConsts[file]
	if tbl == nil {
		tbl = &constTable{slots: map[uint64]int{}}
		t.largeConsts[file] = tbl
	}
	if idx, ok := tbl.slots[value]; ok {
		return idx
	}
	idx := len(tbl.values)
	tbl.slots[value] = idx
	tbl.values = append(tbl.values, value)
	return idx
}

// constTable is the _consts table of a file.
type constTable struct {
	values []uint64
	slots  map[uint64]int // the index of each value
}

// emitLargeConstsDecl returns the `var _consts = [N]uintptr{...}`
// (or [N]uint64) declaration for the given file, or nil when the file has no
// large constants. Values are emitted in ascending slot order so
// the generated file is diff-stable. A memory64 module's table is
// [N]uint64: its values are u64 addresses and offsets (a bounds check
// compares them whole), which a 32-bit host's uintptr cannot hold. So is one
// with the sum of a constant address and an offset past 2^32. On a 64-bit
// host the two have the same layout.
func (t *translator) emitLargeConstsDecl(file int) ast.Decl {
	tbl := t.largeConsts[file]
	if tbl == nil {
		return nil
	}
	values := make([]ast.Expr, len(tbl.values))
	for i, v := range tbl.values {
		values[i] = uintLit(v)
	}
	elt := "uintptr"
	if t.mod.Memory64() || slices.Max(tbl.values) > math.MaxUint32 {
		elt = "uint64"
	}
	arrType := &ast.ArrayType{
		Len: &ast.BasicLit{Kind: token.INT, Value: strconv.Itoa(len(values))},
		Elt: newID(elt),
	}
	name := "_consts"
	if t.inBodyPackage() {
		name = bodyConsts
	}
	return &ast.GenDecl{
		Tok: token.VAR,
		Specs: []ast.Spec{&ast.ValueSpec{
			Names:  []*ast.Ident{newID(name)},
			Values: []ast.Expr{&ast.CompositeLit{Type: arrType, Elts: values}},
		}},
	}
}

// Two kinds of cross-chunk forward live behind these helpers:
//
//   - wasm-function-index forwards (registered via
//     registerLinknameForward during funcRef calls). Local + target
//     name are both Fn<idx>. Emitted by emitWasmFnForwards in either
//     the bare-alias or the wrapper-pair shape (see linknameForwardKind).
//   - named-symbol forwards (registered via registerLinknameSymbol for
//     things like InvokeExportShard_K and InitElemSeg_K_n that aren't a
//     plain wasm function). Local + target name are identical;
//     signature was captured at registration time. Always bare alias —
//     no asm callers, no ABI0 wrapper requirement.
//
// The order is deterministic (ascending funcIdx, then alphabetical
// symbol name) so generated output is diff-stable across runs.
//
// linknameForwardKind selects the source shape emitWasmFnForwards
// produces for each wasm-function forward.
type linknameForwardKind int

const (
	// linknameForwardBare emits a single bare //go:linkname alias
	// with no body. The Go compiler then aliases <local>.FnN
	// directly to the cross-chunk target at link time, with no
	// trampoline frame and no auto-generated ABI0 wrapper.
	// Sufficient when every caller of <local>.FnN is itself Go (the
	// main wasm2go.go file, or the pure-Go fallback bodies in
	// pN_pure.go).
	linknameForwardBare linknameForwardKind = iota
	// linknameForwardWrapperPair emits `_x<fnName>` (linkname-only
	// decl) + `<fnName>` (Go body that tail-calls _x<fnName>).
	// The Go body forces the Go compiler to emit a local ABI0
	// wrapper at <local>.<fnName>.abi0, which the chunk's amd64.s
	// / arm64.s body needs because `CALL ·<fnName>(SB)` resolves
	// into the ABI0 slot. Bare //go:linkname does NOT generate
	// that wrapper (verified on go 1.26.2: every per-chunk asm
	// caller fails to link with `relocation target <pX>.<fnName>
	// not defined` when the wrapper body is absent), so wrapper
	// pairs are required whenever the chunk's asm bundle CALLs
	// the local symbol.
	linknameForwardWrapperPair
	// linknameForwardDeclOnly emits a bare Go function declaration
	// (`func <fnName>(...) ...`) with NO //go:linkname directive
	// and NO body. The chunk's <arch>.s file is expected to provide
	// the body — the gcasm backend emits the per-arch asm that
	// provides that local symbol (transpile.Translate runs gcasm over
	// the pure bodies). Used when the host import path is plan-9-asm-
	// safe: there is no //go:linkname for the Go linker to fuse
	// with the asm-side cross-package CALL — which would otherwise
	// trip the nosplit wrapper cycle observed empirically with
	// linkname + asm-body + function-value-reference + cross-pkg
	// asm CALL all in play — and Go callers route through the
	// auto-generated ABIInternal wrapper that calls the asm TEXT.
	linknameForwardDeclOnly
)

// emitWasmFnForwards returns the //go:linkname forward declarations
// for the cross-chunk wasm functions registered against callerChunk
// during translation. kind picks between the bare-alias and the
// wrapper-pair source shapes (see linknameForwardKind). Returns nil
// when no forwards are registered for the caller.
func (t *translator) emitWasmFnForwards(callerChunk int, kind linknameForwardKind) []ast.Decl {
	forwards := t.linknameForwards[callerChunk]
	if len(forwards) == 0 {
		return nil
	}
	prevChunk := t.currentChunk
	t.currentChunk = callerChunk
	defer func() { t.currentChunk = prevChunk }()

	var decls []ast.Decl
	keys := make([]uint32, 0, len(forwards))
	for k := range forwards {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })

	for _, funcIdx := range keys {
		targetChunk := forwards[funcIdx]
		fnName := t.funcName(funcIdx)
		linknameTarget := fmt.Sprintf("%s/p%d.%s", t.opts.OutputImportPath, targetChunk, fnName)
		ft := t.mod.FuncTypeOf(funcIdx)

		if kind == linknameForwardBare {
			// Nothing names the parameters of a bodiless alias, and a
			// large module declares tens of thousands of them.
			decls = append(decls, &ast.FuncDecl{
				Doc: &ast.CommentGroup{List: []*ast.Comment{
					{Text: fmt.Sprintf("//go:linkname %s %s", fnName, linknameTarget)},
				}},
				Name: newID(fnName),
				Type: t.funcSignatureUnnamed(ft, true /*withModuleParam*/),
			})
			continue
		}

		if kind == linknameForwardDeclOnly {
			decls = append(decls, &ast.FuncDecl{
				Name: newID(fnName),
				Type: t.funcSignature(ft, true /*withModuleParam*/),
			})
			continue
		}

		hiddenName := "_x" + fnName
		decls = append(decls, &ast.FuncDecl{
			Doc: &ast.CommentGroup{List: []*ast.Comment{
				{Text: fmt.Sprintf("//go:linkname %s %s", hiddenName, linknameTarget)},
			}},
			Name: newID(hiddenName),
			Type: t.funcSignature(ft, true /*withModuleParam*/),
		})
		// Build the trampoline body. Parameter names are m, l0, l1, ...
		params := []*ast.Ident{newID("m")}
		for i := range ft.Params {
			params = append(params, newID(fmt.Sprintf("l%d", i)))
		}
		callArgs := make([]ast.Expr, len(params))
		for i, p := range params {
			callArgs[i] = p
		}
		var bodyStmt ast.Stmt
		if len(ft.Results) > 0 {
			bodyStmt = &ast.ReturnStmt{Results: []ast.Expr{
				&ast.CallExpr{Fun: newID(hiddenName), Args: callArgs},
			}}
		} else {
			bodyStmt = &ast.ExprStmt{X: &ast.CallExpr{Fun: newID(hiddenName), Args: callArgs}}
		}
		// //go:noinline prevents the Go inliner from collapsing the
		// trampoline into its caller. Inlining would erase the
		// runtime call boundary that the linker uses to set up the
		// ABI0↔ABIInternal bridge between the asm caller and the
		// linkname-aliased asm callee, leading to scrambled
		// arguments at the target.
		decls = append(decls, &ast.FuncDecl{
			Doc: &ast.CommentGroup{List: []*ast.Comment{
				{Text: "//go:noinline"},
			}},
			Name: newID(fnName),
			Type: t.funcSignature(ft, true /*withModuleParam*/),
			Body: &ast.BlockStmt{List: []ast.Stmt{bodyStmt}},
		})
	}
	return decls
}

// emitNamedSymbolForwards returns the //go:linkname forward
// declarations for the per-callerChunk named-symbol forwards
// (InvokeExportShard_K, InitElemSeg_K_n, …). Always a bare alias —
// these symbols are Go helpers with no asm-side callers, so the
// ABI0-wrapper requirement that drives the wasm-function
// wrapper-pair form does not apply. Returns nil when no
// named-symbol forwards are registered.
func (t *translator) emitNamedSymbolForwards(callerChunk int) []ast.Decl {
	symForwards := t.linknameSymbolForwards[callerChunk]
	if len(symForwards) == 0 {
		return nil
	}
	prevChunk := t.currentChunk
	t.currentChunk = callerChunk
	defer func() { t.currentChunk = prevChunk }()

	symKeys := make([]string, 0, len(symForwards))
	for k := range symForwards {
		symKeys = append(symKeys, k)
	}
	sort.Strings(symKeys)
	var decls []ast.Decl
	for _, name := range symKeys {
		sym := symForwards[name]
		linknameTarget := fmt.Sprintf("%s/p%d.%s", t.opts.OutputImportPath, sym.targetChunk, name)
		if sym.targetChunk == chunkMain {
			linknameTarget = t.opts.OutputImportPath + "." + name
		}
		decls = append(decls, &ast.FuncDecl{
			Doc: &ast.CommentGroup{List: []*ast.Comment{
				{Text: fmt.Sprintf("//go:linkname %s %s", name, linknameTarget)},
			}},
			Name: newID(name),
			Type: sym.signature,
		})
	}
	return decls
}

// registerLinknameSymbol records a //go:linkname forward whose local name and
// target name are identical (different from registerLinknameForward, which
// works off wasm function indices). Used for helper symbols like
// InvokeExportShard_K and InitElemSeg_K_n that are created by the codegen.
func (t *translator) registerLinknameSymbol(callerChunk int, name string, targetChunk int, signature *ast.FuncType) {
	if t.linknameSymbolForwards == nil {
		t.linknameSymbolForwards = map[int]map[string]linknameSymbol{}
	}
	if t.linknameSymbolForwards[callerChunk] == nil {
		t.linknameSymbolForwards[callerChunk] = map[string]linknameSymbol{}
	}
	t.linknameSymbolForwards[callerChunk][name] = linknameSymbol{targetChunk: targetChunk, signature: signature}
}

// addChunkExtraDecl attaches a decl to a specific chunk's file. Used by
// linkname-split mode to land shard funcs and per-chunk init helpers in the
// chunk that owns their underlying wasm functions.
func (t *translator) addChunkExtraDecl(chunkIdx int, decl ast.Decl) {
	if t.chunkExtraDecls == nil {
		t.chunkExtraDecls = map[int][]ast.Decl{}
	}
	t.chunkExtraDecls[chunkIdx] = append(t.chunkExtraDecls[chunkIdx], decl)
}

// wasmMemHardCapBytes mirrors the helpers' wasmMemHardCap: the
// implementation limit memoryGrow enforces on linear-memory size,
// 65534 pages. The two must stay equal — the bounds-coalescing gate
// below and the memFromArg constructor guard both reason with this
// value about a cap the runtime side enforces.
const wasmMemHardCapBytes = (1 << 32) - (1 << 17)

// simdBoundsMemOK reports whether the module's memory can never exceed
// wasmMemHardCapBytes, which the coalesced SIMD bounds check requires
// for exactness, and a fused loop to take an address that goes a
// little past 2^32 for one past the end of memory. Growth is capped by
// memoryGrow and the memFromArg constructor rejects oversized images,
// so only a declared MINIMUM past the cap (65535/65536 pages)
// disqualifies a module.
func (t *translator) simdBoundsMemOK() bool {
	if t.mod.Memory64() {
		// Linear memory is capped at 2^48 (mem64HardCap, enforced by
		// memoryGrow and the constructor), far below the addresses
		// whose sums with the constants of a group wrap.
		return true
	}
	for _, mem := range t.mod.MemorySpace() {
		if uint64(mem.Limits.Min)*65536 > wasmMemHardCapBytes {
			return false
		}
	}
	return true
}

// use marks a stdlib package as needed by the output.
func (t *translator) use(pkg string) { t.imports[pkg] = "" }

// useHelper marks a helper as needed.
func (t *translator) useHelper(name string) {
	t.helpers[name] = true
	if strings.HasPrefix(name, "simd_") {
		// The pure lane ops live in the whole-file SIMD set (scalar
		// reference + per-arch asm), shipped by appendSimdHelperFiles;
		// emitHelpers ignores their names.
		t.usesSimd = true
		// The gcasm memory-op splices need the Module field offsets,
		// which they extract from this probe's captured assembly. A
		// module with no memory has neither the fields nor memory ops.
		if len(t.mod.MemorySpace()) > 0 {
			t.helpers["gcasmMemProbe"] = true
		}
	}
}

// importHandledInternally reports whether a wasm import never surfaces to the
// host because the code generator implements it inline (today: wasi-threads'
// thread-spawn, which becomes a goroutine).
func importHandledInternally(imp wasm.Import) bool {
	return imp.Kind == wasm.ImportFunc && (imp.Module == "wasi" && imp.Name == "thread-spawn" ||
		imp.Module == "wasi_snapshot_preview1" && imp.Name == "thread_spawn")
}

// knownImportModuleOrder is the fixed order of the host-import modules that
// come first: the WASI host interface, then env. The generated constructor
// (New / NewWithWASI) takes one parameter per module the wasm imports, these
// first and in this order, and the Module struct lays out its import fields the
// same way.
var knownImportModuleOrder = []string{"wasi_snapshot_preview1", "env"}

// collectImportModules records the distinct host-import modules the wasm uses:
// those of knownImportModuleOrder in that order, then every other module in the
// order of its first import in the wasm. A module the wasm does not import gets
// no entry, and therefore no constructor parameter.
func (t *translator) collectImportModules() {
	present := map[string]bool{}
	for _, imp := range t.mod.Imports {
		if importHandledInternally(imp) {
			// wasi-threads' thread-spawn never reaches the host — the emitter
			// maps it onto a goroutine spawn — so it must not surface as a
			// constructor parameter / host interface either. A module whose
			// imports are ALL internal disappears from the signature.
			continue
		}
		present[servingModule(imp.Module)] = true
	}
	// Emit the known modules first, in the prescribed order, if the wasm uses them.
	for _, mod := range knownImportModuleOrder {
		if present[mod] {
			t.importedModules = append(t.importedModules, mod)
			delete(present, mod)
		}
	}
	// Every other module gets its own interface + constructor parameter, in
	// first-seen order.
	for _, imp := range t.mod.Imports {
		if mod := servingModule(imp.Module); present[mod] {
			t.importedModules = append(t.importedModules, mod)
			delete(present, mod)
		}
	}
}

// emitImportInterfaces returns one type-decl per distinct import module.
func (t *translator) emitImportInterfaces() []ast.Decl {
	if len(t.mod.Imports) == 0 {
		return nil
	}
	// Functions, globals and tables become interface methods, which the Go
	// embedder implements. Imports of other kinds (tags for EH, e.g.
	// __c_longjmp, and memories) and internal ones (goroutine-backed
	// thread-spawn) never surface. An import made more than once is one method:
	// wasip1_posix_extension's join wasi_snapshot_preview1's interface (see
	// servingModule), for one.
	methods := map[string][]*ast.Field{}
	var taking []ast.Decl // the types and methods of emitTakingHost
	taken := t.takenModules()
	for _, mod := range taken {
		taking = append(taking, t.emitTakingHost(mod))
	}
	seen := map[importKey]bool{}
	for _, imp := range t.hostImports() {
		key := t.importKey(imp)
		if seen[key] {
			continue
		}
		seen[key] = true
		var sig *ast.FuncType
		if imp.Kind == wasm.ImportFunc {
			sig = t.funcSignature(t.mod.Types[imp.TypeIdx], true /*withModuleParam*/)
		} else {
			typ := tableType(imp.Table)
			if imp.Kind == wasm.ImportGlobal {
				typ = importedGlobalType(imp)
			}
			sig = t.funcSignature(wasm.FuncType{}, true /*withModuleParam*/)
			sig.Results = &ast.FieldList{List: []*ast.Field{{Type: typ}}}
		}
		methods[key.module] = append(methods[key.module], &ast.Field{
			Names: []*ast.Ident{newID(t.importMethodName(imp))},
			Type:  sig,
		})
		if slices.Contains(taken, key.module) {
			taking = append(taking, t.emitTakingMethod(imp, sig))
		}
	}
	var decls []ast.Decl
	for _, mod := range t.importedModules {
		decls = append(decls, &ast.GenDecl{
			Tok: token.TYPE,
			Specs: []ast.Spec{&ast.TypeSpec{
				Name: newID(t.importIfaceName(mod)),
				Type: &ast.InterfaceType{Methods: &ast.FieldList{List: methods[mod]}},
			}},
		})
	}
	return append(decls, taking...)
}

// funcSignature returns a *ast.FuncType for the given wasm signature. If
// withModuleParam is true, the first parameter is `m *Module` (or
// `*mod.Module` in chunk context). Parameter names are emitted only for
// function declarations (where the body needs to reference them); call sites
// that need a typed function value should use funcSignatureUnnamed instead.
func (t *translator) funcSignature(ft wasm.FuncType, withModuleParam bool) *ast.FuncType {
	return t.funcSignatureNamed(ft, withModuleParam, true)
}

// funcSignatureUnnamed returns a *ast.FuncType without parameter names.
// Used in call_indirect type assertions where names are decorative — Go
// allows e.g. `func(*Module, int32, int32) int32` and gofmt prefers the
// unnamed form for type expressions inside type assertions.
func (t *translator) funcSignatureUnnamed(ft wasm.FuncType, withModuleParam bool) *ast.FuncType {
	return t.funcSignatureNamed(ft, withModuleParam, false)
}

func (t *translator) funcSignatureNamed(ft wasm.FuncType, withModuleParam, named bool) *ast.FuncType {
	params := &ast.FieldList{}
	if withModuleParam {
		field := &ast.Field{Type: t.moduleType()}
		if named {
			field.Names = []*ast.Ident{newID("m")}
		}
		params.List = append(params.List, field)
	}
	for i, p := range ft.Params {
		field := &ast.Field{Type: goTypeOf(p)}
		if named {
			field.Names = []*ast.Ident{newID(fmt.Sprintf("l%d", i))}
		}
		params.List = append(params.List, field)
	}
	var results *ast.FieldList
	if len(ft.Results) > 0 {
		results = &ast.FieldList{}
		for _, r := range ft.Results {
			results.List = append(results.List, &ast.Field{Type: goTypeOf(r)})
		}
	}
	return &ast.FuncType{Params: params, Results: results}
}

// emitModuleStruct returns the Module type declaration.
func (t *translator) emitModuleStruct() ast.Decl {
	var fields []*ast.Field

	if len(t.mod.MemorySpace()) > 0 {
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{newID(t.fieldName("memory"))},
			Type:  &ast.ArrayType{Elt: newID("byte")},
		})
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{newID(t.fieldName("maxMem"))},
			Type:  newID("uint64"),
		})
		// M caches unsafe.Pointer(unsafe.SliceData(memory)) so every
		// load/store can deref through m.M without re-fetching the
		// slice header per access. New() initialises it; memoryGrow
		// updates it whenever it reallocates the backing array.
		// Reslice grows leave m.M alone (slice header data pointer
		// is stable under append-within-cap).
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{newID("M")},
			Type:  &ast.SelectorExpr{X: newID("unsafe"), Sel: newID("Pointer")},
		})
		t.use("unsafe")
	}
	if t.opts.OutlineMinValues > 0 {
		// Boundary scratch for packed outlined-loop calls: the caller
		// fills, the callee prologue drains, so one per-module array
		// suffices at any nesting depth.
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{newID(t.fieldName("outlinePack"))},
			Type: &ast.ArrayType{
				Len: &ast.BasicLit{Kind: token.INT, Value: "128"},
				Elt: newID("uint64"),
			},
		})
	}

	// The propagating-exception state, when the module uses EH. A wasm
	// exception travels as module state plus a check-and-branch after every
	// call that may raise one, so EH code stays ordinary straight-line Go.
	// Value fields on purpose: a wasi-threads agent runs on a struct COPY,
	// which makes the state per-execution-context for free (an exception
	// belongs to one thread, exactly like a global).
	if t.excSlots > 0 {
		fields = append(fields,
			&ast.Field{
				Names: []*ast.Ident{newID(t.fieldName("excPending"))},
				Type:  newID("int32"),
			},
			&ast.Field{
				Names: []*ast.Ident{newID(t.fieldName("excTag"))},
				Type:  newID("uint32"),
			},
			&ast.Field{
				Names: []*ast.Ident{newID(t.fieldName("excVals"))},
				Type:  &ast.ArrayType{Len: intLit(int64(t.excSlots)), Elt: newID("uint64")},
			})
	}

	t.eachTable(func(_ uint32, field string, tab wasm.TableType) {
		fields = append(fields, &ast.Field{Names: []*ast.Ident{newID(t.fieldName(field))}, Type: tableType(tab)})
	})
	for i := range t.passiveElements() {
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{newID(t.fieldName(fmt.Sprintf("e%d", i)))},
			Type:  &ast.ArrayType{Elt: newID("any")},
		})
	}

	for i, g := range t.mod.Globals {
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{newID(t.fieldName(fmt.Sprintf("g%d", int(t.mod.NumImportedGlobals)+i)))},
			Type:  goTypeOf(g.Type.Type),
		})
	}
	t.eachImportedGlobal(func(field string, imp wasm.Import) {
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{newID(t.fieldName(field))},
			Type:  importedGlobalType(imp),
		})
	})

	fields = append(fields, t.tailFields()...)

	for _, mod := range t.importedModules {
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{t.importNames.fields[mod]},
			Type:  newID(t.importIfaceName(mod)),
		})
	}

	// memMu serialises memory-slice-header mutations (memoryGrow) against
	// out-of-band host access (accessMemory). Declared LAST so the
	// memory/maxMem/M offsets the generated asm hardcodes (moduleMOffset)
	// are unaffected.
	if len(t.mod.MemorySpace()) > 0 {
		// memMu/memSize/threads are pointers: a wasi-threads agent runs on
		// a struct COPY of the Module (own globals, shared everything else),
		// and this state must stay shared across the copies.
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{newID(t.fieldName("memMu"))},
			Type:  &ast.StarExpr{X: &ast.SelectorExpr{X: newID("sync"), Sel: newID("Mutex")}},
		})
		t.use("sync")

		// memSize is the CURRENT linear-memory size in bytes. For a shared
		// memory (threads proposal) the slice header is immutable after
		// New() — len == cap == the declared maximum, reserved once as
		// virtual address space that only becomes resident as the guest
		// touches it — so growth is an atomic store here, once the pages are
		// open (see memoryGrow), and the data
		// pointer other agents deref through never moves. Size-consulting
		// helpers read this atomically; the hot load/store path reads
		// neither (it derefs m.M), so threads cost it nothing.
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{newID(t.fieldName("memSize"))},
			Type:  &ast.StarExpr{X: &ast.SelectorExpr{X: newID("atomic"), Sel: newID("Uint64")}},
		})
		t.use("sync/atomic")
		// dataSegs are the module's PASSIVE data segments (views into the
		// embedded data blob), indexed by their original data-section index —
		// memory.init names them by that index. Active segments hold nil (a
		// memory.init on one traps, same as post-drop). data.drop nils the
		// entry out.
		if t.hasPassiveData() {
			fields = append(fields, &ast.Field{
				Names: []*ast.Ident{newID(t.fieldName("dataSegs"))},
				Type:  &ast.ArrayType{Elt: &ast.ArrayType{Elt: newID("byte")}},
			})
		}
		// dataEnd is where the data segments stop and BSS begins. The
		// constructor seeds it from the ACTIVE segments (their extent is known
		// here, at compile time) and memoryInit raises it for the PASSIVE ones,
		// whose destinations are wasm constants the host cannot see until the
		// start section runs them. SharedImage is the consumer: it may share
		// everything below this line and must zero everything above it.
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{newID(t.fieldName("dataEnd"))},
			Type:  newID("uint64"),
		})
		// memShared records whether the memory was declared shared, which
		// is what makes the reslice-free grow above legal.
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{newID(t.fieldName("memShared"))},
			Type:  newID("bool"),
		})
		// threads holds the wasi-threads agents (a wasm thread is a
		// goroutine) and the wait/notify parking lot. Zero-sized until the
		// guest actually spawns or blocks.
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{newID(t.fieldName("threads"))},
			Type:  &ast.StarExpr{X: t.threadPoolTypeExpr()},
		})
		// threadStart carries the wasi_thread_start export as a function
		// value: multi-package output emits exports as free functions in the
		// main package, so base's threadSpawn helper cannot reach them any
		// other way (no method to assert, no upward import). The field name
		// and the start_arg width follow the module's start_arg
		// (threadStartArg64): an i64 linear-memory pointer is read by the
		// threadSpawn_m64 helper through the threadStart64 field.
		threadStartField, argType := "threadStart", "int32"
		if t.threadStartArg64() {
			threadStartField, argType = "threadStart64", "int64"
		}
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{newID(t.fieldName(threadStartField))},
			Type: &ast.FuncType{Params: &ast.FieldList{List: []*ast.Field{
				{Type: t.moduleType()}, {Type: newID("int32")}, {Type: newID(argType)},
			}}},
		})
		// forkChild and forkModule are what a fork of an instance runs (see
		// emitForkModule); nil in a module without the fork child export.
		if t.wasmImportsWasi() {
			fields = append(fields,
				&ast.Field{
					Names: []*ast.Ident{newID(t.fieldName("forkChild"))},
					Type: &ast.FuncType{
						Params:  &ast.FieldList{List: []*ast.Field{{Type: t.moduleType()}}},
						Results: &ast.FieldList{List: []*ast.Field{{Type: newID("int32")}}},
					},
				},
				&ast.Field{
					Names: []*ast.Ident{newID(t.fieldName("forkModule"))},
					Type:  t.forkModuleType(),
				})
		}
		// memReserve is the part of the guarded reservation backing the
		// memory that memory.grow may open in place (see the
		// initLinearMemory and adoptCallerMemory helpers); nil otherwise.
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{newID(t.fieldName("memReserve"))},
			Type:  &ast.ArrayType{Elt: newID("byte")},
		})
	}
	// excTags are the tags that excTag counts, and excOthers is whether the
	// instance takes the exceptions of functions of others in tables (see
	// linked_tags.go). No asm has their offsets, and they change that of no
	// other field.
	if t.mod.SharesTags() {
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{newID(t.fieldName("excTags"))},
			Type:  &ast.ArrayType{Elt: t.helperRef("knownTag")},
		})
	}
	if t.takesFromTables() {
		fields = append(fields, &ast.Field{Names: []*ast.Ident{newID(t.fieldName("excOthers"))}, Type: newID("bool")})
	}

	// The step budget (see steps.go.txt): the count of the running code
	// and the slice it was given are value fields, so that a wasi-threads
	// agent, which runs on a struct copy, counts its own; what the
	// instance and its agents share is behind the pointer. Declared last,
	// with the other fields no asm hardcodes the offset of.
	if t.opts.StepBudget {
		fields = append(fields,
			&ast.Field{Names: []*ast.Ident{newID(t.fieldName("stepsLeft"))}, Type: newID("int64")},
			&ast.Field{Names: []*ast.Ident{newID(t.fieldName("stepsSlice"))}, Type: newID("int64")},
			&ast.Field{Names: []*ast.Ident{newID(t.fieldName("stepsShared"))}, Type: &ast.StarExpr{X: t.stepBudgetType()}},
		)
	}
	// memLink is the memory once instances of several modules have it.
	if t.linksMemory() {
		fields = append(fields, &ast.Field{Names: []*ast.Ident{newID(t.fieldName("memLink"))}, Type: t.linkedMemoryType()})
	}

	return &ast.GenDecl{
		Tok: token.TYPE,
		Specs: []ast.Spec{&ast.TypeSpec{
			Name: newID("Module"),
			Type: &ast.StructType{Fields: &ast.FieldList{List: fields}},
		}},
	}
}

// blobSpan is a byte range in the embedded data.bin blob.
type blobSpan struct {
	start  int
	length int
}

// hasPassiveData reports whether the module carries passive data segments
// (LLVM's shared-memory output always does) and a memory to copy them to.
func (t *translator) hasPassiveData() bool {
	return len(t.mod.MemorySpace()) > 0 && slices.ContainsFunc(t.mod.Datas, func(ds wasm.DataSegment) bool { return ds.Passive })
}

// newMode selects which constructor emitNewFuncsMode is building.
type newMode int

const (
	// newAlloc allocates and initializes the linear memory itself: New,
	// NewWithWASI, NewWithWASIReserve.
	newAlloc newMode = iota
	// newFromMemory takes the memory from the caller (NewWithMemory) and skips
	// copying the active data segments into it — the caller's memory already
	// holds them. The start section still runs, because the caller's memory is
	// an image of the data segments and nothing more.
	newFromMemory
	// newFromSnapshot takes the memory AND the wasm globals from the caller
	// (NewFromSnapshot): a snapshot of an instance that has already been fully
	// initialized. Nothing is re-run — not the data segments, not the start
	// section — because everything they would do is already in the snapshot,
	// and re-running the start section over it would trap on its own
	// already-ran flag. What the module's code wrote into tables and into
	// globals that hold references is not: both are as declared.
	newFromSnapshot
)

// emitNewFuncs emits the constructor family: the allocating ones, plus the two
// that take the linear memory from the caller. Those two are the hook an
// embedding needs to share memory across instances (map an image copy-on-write
// and its unwritten pages cost nothing per instance) — NewWithMemory for an
// image of the data segments, NewFromSnapshot for an image of a whole
// initialized instance.
func (t *translator) emitNewFuncs() ([]ast.Decl, error) {
	decls, err := t.emitNewFuncsMode(newAlloc)
	if err != nil {
		return nil, err
	}
	if len(t.mod.MemorySpace()) > 0 {
		decls = append(decls, t.initialMemoryBytesConst())
		for _, mode := range []newMode{newFromMemory, newFromSnapshot} {
			more, err := t.emitNewFuncsMode(mode)
			if err != nil {
				return nil, err
			}
			decls = append(decls, more...)
		}
	}
	if _, ok := t.forkChildExport(); ok {
		decls = append(decls, t.emitForkModule())
	}
	return decls, nil
}

// forkChildExportName is the export a fork of an instance enters the child
// through: a function of type () -> i32 that runs the child and returns its
// exit status.
const forkChildExportName = "__wasip1_posix_extension_fork_child"

// forkChildExport returns the function index of the module's fork child
// export (see isForkChild).
func (t *translator) forkChildExport() (funcIdx uint32, ok bool) {
	idx, ok := t.funcExport(forkChildExportName)
	return idx, ok && isForkChild(t.mod, idx)
}

// isForkChild reports whether funcIdx, the function of the export
// forkChildExportName, can be a fork child entry: it is of type () -> i32,
// and mod has what a fork needs, the wasi runtime and a linear memory. The
// constructor of the child must not place elements where the host says, which
// can be another place each time, nor into a table of the host.
func isForkChild(mod *wasm.Module, funcIdx uint32) bool {
	if len(mod.MemorySpace()) == 0 || !slices.ContainsFunc(mod.Imports, func(imp wasm.Import) bool {
		return !importHandledInternally(imp) && servedByWASI(imp.Module)
	}) || slices.ContainsFunc(mod.Elements, wasm.ElementSegment.Late) {
		return false
	}
	ft := mod.FuncTypeOf(funcIdx)
	return len(ft.Params) == 0 && len(ft.Results) == 1 && ft.Results[0] == wasm.ValI32
}

// funcExport returns the function index of the function export name, if
// the module has it and its function is reachable.
func (t *translator) funcExport(name string) (funcIdx uint32, ok bool) {
	for _, exp := range t.mod.Exports {
		if exp.Kind == wasm.ExportFunc && exp.Name == name && t.funcReachable(exp.Index) {
			return exp.Index, true
		}
	}
	return 0, false
}

// emitForkModule emits forkModule, which every constructor of a module with
// the fork child export puts in the Module's forkModule field (its forkChild
// field gets the export itself). It lives with the constructors, which the
// wasi runtime cannot name from the base package of multi-package output.
func (t *translator) emitForkModule() ast.Decl {
	args := t.importArgs(newID("wasi"), t.importFieldRef)
	args = append(args, newID("memory"), newID("memSize"),
		&ast.CallExpr{Fun: t.helperRef("saveGlobals"), Args: []ast.Expr{newID("m")}})
	field := func(x, name string) ast.Expr {
		return &ast.SelectorExpr{X: newID(x), Sel: newID(t.fieldName(name))}
	}
	carry := func(name string) ast.Stmt {
		return &ast.AssignStmt{Tok: token.ASSIGN, Lhs: []ast.Expr{field("c", name)}, Rhs: []ast.Expr{field("m", name)}}
	}
	ctor, keep := "NewFromSnapshot", carry("maxMem")
	if t.memInstanceLimit() {
		// The child's limit is its parent's from the start: the runtime
		// sizes its reservation by it (reservationLimit), and its
		// accesses are compared with it.
		ctor = "newFromSnapshotLimit"
		args = append(args, field("m", "maxMem"))
		keep = nil
	}
	body := []ast.Stmt{
		&ast.AssignStmt{Tok: token.DEFINE, Lhs: []ast.Expr{newID("c")}, Rhs: []ast.Expr{
			&ast.CallExpr{Fun: newID(ctor), Args: args},
		}},
	}
	if keep != nil {
		body = append(body, keep)
	}
	body = append(body, carry("dataEnd"))
	if t.hasPassiveData() {
		t.use("slices")
		body = append(body, &ast.AssignStmt{Tok: token.ASSIGN, Lhs: []ast.Expr{field("c", "dataSegs")}, Rhs: []ast.Expr{
			&ast.CallExpr{Fun: &ast.SelectorExpr{X: newID("slices"), Sel: newID("Clone")}, Args: []ast.Expr{field("m", "dataSegs")}},
		}})
	}
	// The globals saveGlobals leaves out (see emitGlobalsSnapshot) that may
	// differ in a new instance: the variables that hold a reference, and
	// what the host gives, which can be something else each time.
	body = append(body, t.forkImportedGlobals()...)
	for i, g := range t.mod.Globals {
		if g.Type.Mutable && g.Type.Type.IsRef() || !g.Type.Mutable && wasm.ReadsGlobal(g.Init) {
			body = append(body, carry(fmt.Sprintf("g%d", int(t.mod.NumImportedGlobals)+i)))
		}
	}
	tables := ""
	if stmts := t.copyTables("c", "m"); len(stmts) > 0 {
		body = append(body, stmts...)
		tables = "its tables and element segments, "
	}
	if t.mod.SharesTags() {
		body = append(body, carry("excTags"))
		tables += "its tags, "
	}
	if t.takesFromTables() {
		body = append(body, carry("excOthers"))
	}
	body = append(body, &ast.ReturnStmt{Results: []ast.Expr{newID("c")}})
	return &ast.FuncDecl{
		Doc: &ast.CommentGroup{List: []*ast.Comment{{
			Text: "// forkModule builds an instance from memory, a copy of m's memory of\n" +
				"// memSize bytes, and the rest of m's state (NewFromSnapshot): its\n" +
				"// globals, " + tables + "the memory's ceiling, its dropped data segments and dataEnd.\n" +
				"// Its wasi import is wasi and its other imports are m's. A shared\n" +
				"// memory is as long as m's: the memory's ceiling.",
		}}},
		Name: newID("forkModule"),
		Type: t.forkModuleType(),
		Body: &ast.BlockStmt{List: body},
	}
}

// forkModuleType is the type of forkModule (see emitForkModule), as the
// package being emitted names it.
func (t *translator) forkModuleType() *ast.FuncType {
	param := func(name string, typ ast.Expr) *ast.Field {
		return &ast.Field{Names: []*ast.Ident{newID(name)}, Type: typ}
	}
	return &ast.FuncType{
		Params: &ast.FieldList{List: []*ast.Field{
			param("m", t.moduleType()),
			param("wasi", &ast.StarExpr{X: t.baseRef("WasiStubs")}),
			param("memory", &ast.ArrayType{Elt: newID("byte")}),
			param("memSize", newID("uint64")),
		}},
		Results: &ast.FieldList{List: []*ast.Field{{Type: t.moduleType()}}},
	}
}

// importArgs returns the import arguments of a constructor call, in the
// order of t.importedModules: wasi for wasi_snapshot_preview1 and imp(mod)
// for any other module.
func (t *translator) importArgs(wasi ast.Expr, imp func(mod string) ast.Expr) []ast.Expr {
	var args []ast.Expr
	for _, mod := range t.importedModules {
		if mod == wasiModule {
			args = append(args, wasi)
			continue
		}
		args = append(args, imp(mod))
	}
	return args
}

// initialMemoryBytesConst emits the module's declared initial linear-memory
// size as an exported constant. It is what NewWithMemory's memSize parameter
// must be when the caller-provided memory is FRESH (all zeros, e.g. a
// MAP_SHARED mapping handed to an in-place image builder) and the caller has
// installed the active data segments in it (InstallDataSegments): the
// constructor then runs initialization exactly as the allocating constructor
// would. NewWithMemory itself never writes the data segments: it cannot tell
// a fresh memory from an image that holds them, and writing over an image
// would fault in a private copy of every page and undo the sharing.
func (t *translator) initialMemoryBytesConst() ast.Decl {
	return &ast.GenDecl{
		Tok: token.CONST,
		Specs: []ast.Spec{&ast.ValueSpec{
			Names:  []*ast.Ident{newID("InitialMemoryBytes")},
			Values: []ast.Expr{uintLit(t.mod.MemorySpace()[0].Limits.Min * 65536)},
		}},
	}
}

// installDataSegmentsFunc emits InstallDataSegments(memory []byte), which
// copies the module's active data segments into memory as the allocating
// constructors copy them into the memory they allocate (calls are their
// copies, run on a Module that has only the memory). It is what a caller
// that hands NewWithMemory a FRESH memory runs first, since NewWithMemory
// takes the memory as it is. Passive segments are not copied: the start
// section installs them, in every constructor that runs it.
func (t *translator) installDataSegmentsFunc(calls []ast.Stmt) ast.Decl {
	body := &ast.BlockStmt{List: []ast.Stmt{
		&ast.AssignStmt{
			Tok: token.DEFINE,
			Lhs: []ast.Expr{newID("m")},
			Rhs: []ast.Expr{&ast.UnaryExpr{Op: token.AND, X: &ast.CompositeLit{Type: t.moduleTypeName()}}},
		},
		&ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{t.fieldRef("memory")},
			Rhs: []ast.Expr{newID("memory")},
		},
	}}
	body.List = append(body.List, calls...)
	if len(calls) == 0 {
		body.List = append(body.List, &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{newID("_")},
			Rhs: []ast.Expr{newID("m")},
		})
	}
	return &ast.FuncDecl{
		Doc: &ast.CommentGroup{List: []*ast.Comment{
			{Text: "// InstallDataSegments copies the module's active data segments into"},
			{Text: "// memory, as New does into the memory it allocates. NewWithMemory takes"},
			{Text: "// its memory as it is: a fresh memory (all zeros, InitialMemoryBytes"},
			{Text: "// long or more) gets the segments from here first."},
		}},
		Name: newID("InstallDataSegments"),
		Type: &ast.FuncType{Params: &ast.FieldList{List: []*ast.Field{{
			Names: []*ast.Ident{newID("memory")},
			Type:  &ast.ArrayType{Elt: newID("byte")},
		}}}},
		Body: body,
	}
}

// memLenExpr is uint64(len(memory)): with a caller-supplied memory the
// allocation itself is the ceiling, so the wasm's declared maximum does not
// enter into it.
func memLenExpr() ast.Expr {
	return &ast.CallExpr{
		Fun:  newID("uint64"),
		Args: []ast.Expr{&ast.CallExpr{Fun: newID("len"), Args: []ast.Expr{newID("memory")}}},
	}
}

// emitNewFuncsMode builds the constructors of mode: New and those that call it,
// or the ones that take the linear memory (and the size the guest sees) from
// parameters, with the same body otherwise.
func (t *translator) emitNewFuncsMode(mode newMode) ([]ast.Decl, error) {
	memFromArg := mode != newAlloc
	// NewWithMemory and NewWithLinkedMemory are one body, newWithMemory, which
	// has the linked memory as a parameter: nil with the one of the caller.
	linkable := mode == newFromMemory && t.importsLinkedMemory()
	primaryName := "New"
	emitNativeWASIWrapper := false
	if t.wasmImportsWasi() {
		// The function that actually does all the setup work is renamed
		// to NewWithWASI; the simple-form New() will be appended below
		// as a thin delegator.
		primaryName = "NewWithWASI"
		emitNativeWASIWrapper = true
	}

	// When the module has linear memory and we're emitting the WASI-wrapper
	// family, the full-body constructor becomes
	// NewWithWASIReserve(..., reserveBytes int): callers pre-size the initial
	// linear-memory slice capacity so the first memory.grow calls extend len
	// into spare capacity (a zero-copy reslice) instead of reallocating and
	// copying the whole linear memory. NewWithWASI delegates with a default
	// headroom. See the memory-init block below for why this matters.
	emitReserve := emitNativeWASIWrapper && len(t.mod.MemorySpace()) > 0
	if emitReserve {
		primaryName = "NewWithWASIReserve"
	}

	var params []*ast.Field
	for _, mod := range t.importedModules {
		params = append(params, &ast.Field{
			Names: []*ast.Ident{t.importNames.params[mod]},
			Type:  t.importIfaceTypeRef(mod),
		})
	}
	// modParams is the import-only signature (no reserveBytes), used to build
	// the thin NewWithWASI / New delegators. The primary gets reserveBytes
	// appended when emitReserve.
	modParams := params
	if memFromArg {
		primaryName = "NewWithMemory"
		emitReserve = false
		params = append(append([]*ast.Field{}, params...),
			&ast.Field{Names: []*ast.Ident{newID("memory")}, Type: &ast.ArrayType{Elt: newID("byte")}},
			&ast.Field{Names: []*ast.Ident{newID("memSize")}, Type: newID("uint64")},
		)
		if mode == newFromSnapshot {
			primaryName = "NewFromSnapshot"
			params = append(params, &ast.Field{
				Names: []*ast.Ident{newID("globals")},
				Type:  &ast.ArrayType{Elt: newID("uint64")},
			})
			if t.memInstanceLimit() {
				// The body takes the instance's limit as a parameter
				// (newFromSnapshotLimit): forkModule gives a child its
				// parent's, which the memory handed in may be shorter
				// than. NewFromSnapshot delegates with the memory's
				// length.
				primaryName = "newFromSnapshotLimit"
				params = append(params, &ast.Field{Names: []*ast.Ident{newID("limit")}, Type: newID("uint64")})
			}
		}
		if linkable {
			primaryName = "newWithMemory"
			params = append(params, &ast.Field{Names: []*ast.Ident{newID("linked")}, Type: t.linkedMemoryType()})
		}
	} else if emitReserve {
		params = append(append([]*ast.Field{}, params...), &ast.Field{
			Names: []*ast.Ident{newID("reserveBytes")},
			Type:  newID("int"),
		})
	}

	body := &ast.BlockStmt{}

	// m := &Module{<host imports>}
	composite := &ast.CompositeLit{Type: t.moduleTypeName()}
	for _, mod := range t.importedModules {
		composite.Elts = append(composite.Elts, &ast.KeyValueExpr{
			Key:   t.importNames.fields[mod],
			Value: t.importNames.params[mod],
		})
	}
	if t.opts.StepBudget {
		composite.Elts = append(composite.Elts, &ast.KeyValueExpr{
			Key:   newID(t.fieldName("stepsShared")),
			Value: &ast.UnaryExpr{Op: token.AND, X: &ast.CompositeLit{Type: t.stepBudgetType()}},
		})
	}
	if t.mod.SharesTags() {
		composite.Elts = append(composite.Elts, &ast.KeyValueExpr{
			Key:   newID(t.fieldName("excTags")),
			Value: &ast.CallExpr{Fun: t.helperRef("newTags")},
		})
	}
	body.List = append(body.List, &ast.AssignStmt{
		Tok: token.DEFINE,
		Lhs: []ast.Expr{newID("m")},
		Rhs: []ast.Expr{&ast.UnaryExpr{Op: token.AND, X: composite}},
	})
	if t.mod.NumImportedTags == 0 { // else LinkTags does it
		body.List = append(body.List, t.takeFromOthers()...)
	}
	// The start section runs guest code here.
	body.List = append(body.List, t.propagatingEntryStmts()...)
	body.List = append(body.List, t.initImportedGlobals()...)

	// defaultReserveCap is the initial linear-memory slice capacity that
	// NewWithWASI (and the non-WASI New) pass when emitReserve: minBytes plus
	// a 25% headroom, so typical start-up grows are zero-copy reslices.
	var defaultReserveCap uint64

	// Memory init.
	memoryInit := len(body.List)
	if len(t.mod.MemorySpace()) > 0 {
		mem := t.mod.MemorySpace()[0]
		// The minimum is at most the memory's limit (see
		// validateMemory64Limit).
		minBytesU := mem.Limits.Min * 65536
		maxBytes := t.memoryMax()
		defaultReserveCap = minBytesU + minBytesU/4
		// Choose the make() capacity arg. NewWithWASIReserve uses the caller's
		// reserveBytes clamped up to minBytes (make panics if cap < len);
		// every other constructor uses the default headroom literal.
		var capArg ast.Expr
		if emitReserve {
			body.List = append(body.List,
				&ast.AssignStmt{
					Tok: token.DEFINE,
					Lhs: []ast.Expr{newID("__memcap")},
					Rhs: []ast.Expr{newID("reserveBytes")},
				},
				&ast.IfStmt{
					Cond: &ast.BinaryExpr{X: newID("__memcap"), Op: token.LSS, Y: uintLit(minBytesU)},
					Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
						Tok: token.ASSIGN,
						Lhs: []ast.Expr{newID("__memcap")},
						Rhs: []ast.Expr{uintLit(minBytesU)},
					}}},
				},
			)
			capArg = newID("__memcap")
		} else {
			capArg = uintLit(defaultReserveCap)
		}
		// A SHARED memory (threads proposal, which requires a declared
		// maximum) is allocated at its ceiling LENGTH once: other agents
		// deref the data pointer concurrently, so the backing array must
		// never move and the slice must never be re-made. Growth then opens
		// the pages and stores the size (memSize) atomically, and the hot
		// load/store path stays lock- and atomic-free.
		//
		// The ceiling is a RUNTIME value, not the wasm's declared maximum:
		// NewWithReserve's caller passes the memory cap it wants to enforce,
		// and a host that means to allow more than the module declares is
		// entitled to — the declared max is a property of the binary, not a
		// policy. Untouched pages of the allocation never become resident
		// (Go mmaps a large slice; the OS pages it in on demand), so a
		// generous ceiling costs address space, not memory.
		lenArg := ast.Expr(uintLit(minBytesU))
		if memFromArg {
			// The caller owns the allocation: it may be a copy-on-write map
			// of a pre-initialized image shared by every instance. Nothing
			// here may touch it — a write would fault in a private copy of
			// the page and undo the sharing.
			lenArg = nil
			capArg = nil
		} else if mem.Limits.Shared {
			ceiling := uintLit(maxBytes)
			if emitReserve {
				// __memcap is reserveBytes clamped up to minBytes; for a
				// shared memory it IS the ceiling, so a caller passing 0
				// falls back to the declared maximum rather than to a
				// headroom that could not grow later. __memcap is an int,
				// and the ceiling can be more than an int holds where int
				// is 32 bits: it is compared as a uint64, and what is
				// assigned is the ceiling clamped to the largest int,
				// min(ceiling, uint64(^uint(0)>>1)), a constant that fits
				// int on every architecture.
				maxInt := &ast.CallExpr{Fun: newID("uint64"), Args: []ast.Expr{&ast.BinaryExpr{
					X:  &ast.UnaryExpr{Op: token.XOR, X: &ast.CallExpr{Fun: newID("uint"), Args: []ast.Expr{intLit(0)}}},
					Op: token.SHR,
					Y:  intLit(1),
				}}}
				body.List = append(body.List, &ast.IfStmt{
					Cond: &ast.BinaryExpr{
						X:  &ast.CallExpr{Fun: newID("uint64"), Args: []ast.Expr{newID("__memcap")}},
						Op: token.LSS,
						Y:  ceiling,
					},
					Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
						Tok: token.ASSIGN,
						Lhs: []ast.Expr{newID("__memcap")},
						Rhs: []ast.Expr{&ast.CallExpr{Fun: newID("int"), Args: []ast.Expr{
							&ast.CallExpr{Fun: newID("min"), Args: []ast.Expr{ceiling, maxInt}},
						}}},
					}}},
				})
				capArg = newID("__memcap")
			} else {
				capArg = ceiling
			}
		}
		var memRhs ast.Expr
		if memFromArg {
			memRhs = newID("memory")
		} else {
			// The memory goes in a guarded reservation, which confines
			// every access the generated code can form to the instance
			// (see helpers/linearmem_guard.go).
			memRhs = &ast.CallExpr{
				Fun: t.helperRef("initLinearMemory"),
				Args: []ast.Expr{
					newID("m"),
					&ast.CallExpr{Fun: newID("uint64"), Args: []ast.Expr{lenArg}},
					&ast.CallExpr{Fun: newID("uint64"), Args: []ast.Expr{capArg}},
				},
			}
		}
		// memSize is the size the guest sees; for a shared memory it is the
		// only thing growth changes.
		// The pointered shared-state fields exist exactly once, on the
		// PRIMARY module; agent clones copy the pointers and share them.
		body.List = append(body.List, &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{t.fieldRef("memMu")},
			Rhs: []ast.Expr{&ast.UnaryExpr{Op: token.AND, X: &ast.CompositeLit{
				Type: &ast.SelectorExpr{X: newID("sync"), Sel: newID("Mutex")},
			}}},
		})
		body.List = append(body.List, &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{t.fieldRef("memSize")},
			Rhs: []ast.Expr{&ast.UnaryExpr{Op: token.AND, X: &ast.CompositeLit{
				Type: &ast.SelectorExpr{X: newID("atomic"), Sel: newID("Uint64")},
			}}},
		})
		body.List = append(body.List, &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{t.fieldRef("threads")},
			Rhs: []ast.Expr{&ast.UnaryExpr{Op: token.AND, X: &ast.CompositeLit{
				Type: t.threadPoolTypeExpr(),
			}}},
		})
		// maxMem first: where each instance has a limit of its own, the
		// runtime sizes the memory's reservation by it (reservationLimit).
		// That limit is reserveBytes, as a non-shared memory64's own
		// (Options.Memory64InstanceLimit): 0, or more than the module's
		// limit, gives the module's limit, and less than the minimum gives
		// the minimum.
		var instanceLimit ast.Expr
		// A memory handed in may grow as far as it is long, and where
		// that is the instance's limit, no further than the module's:
		// the runtime reserves no more than the module's limit plus the
		// guard for it.
		handedMaxExpr := memLenExpr()
		if t.memInstanceLimit() {
			given := memLenExpr()
			if mode == newFromSnapshot {
				given = newID("limit")
			}
			handedMaxExpr = &ast.CallExpr{Fun: newID("min"), Args: []ast.Expr{given, uintLit(t.linearMemoryLimit())}}
		}
		// A shared memory is allocated at its ceiling (above), which is then
		// the instance's limit: its reservation holds no more than that.
		if t.memInstanceLimit() && emitReserve && !memFromArg {
			limit := t.linearMemoryLimit()
			body.List = append(body.List,
				&ast.AssignStmt{
					Tok: token.DEFINE,
					Lhs: []ast.Expr{newID("__memlimit")},
					Rhs: []ast.Expr{&ast.CallExpr{Fun: newID("uint64"), Args: []ast.Expr{newID("reserveBytes")}}},
				},
				&ast.IfStmt{
					Cond: &ast.BinaryExpr{
						X:  &ast.BinaryExpr{X: newID("reserveBytes"), Op: token.LEQ, Y: uintLit(0)},
						Op: token.LOR,
						Y:  &ast.BinaryExpr{X: newID("__memlimit"), Op: token.GTR, Y: uintLit(limit)},
					},
					Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
						Tok: token.ASSIGN, Lhs: []ast.Expr{newID("__memlimit")}, Rhs: []ast.Expr{uintLit(limit)},
					}}},
				},
				&ast.IfStmt{
					Cond: &ast.BinaryExpr{X: newID("__memlimit"), Op: token.LSS, Y: uintLit(minBytesU)},
					Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
						Tok: token.ASSIGN, Lhs: []ast.Expr{newID("__memlimit")}, Rhs: []ast.Expr{uintLit(minBytesU)},
					}}},
				},
				// The capacity a host without a reservation allocates
				// (__memcap, reserveBytes raised to the minimum) is no
				// more than the limit.
				&ast.IfStmt{
					Cond: &ast.BinaryExpr{X: &ast.CallExpr{Fun: newID("uint64"), Args: []ast.Expr{newID("__memcap")}}, Op: token.GTR, Y: newID("__memlimit")},
					Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
						Tok: token.ASSIGN, Lhs: []ast.Expr{newID("__memcap")}, Rhs: []ast.Expr{&ast.CallExpr{Fun: newID("int"), Args: []ast.Expr{newID("__memlimit")}}},
					}}},
				},
			)
			instanceLimit = newID("__memlimit")
		}
		maxRhs := ast.Expr(uintLit(maxBytes))
		if memFromArg {
			maxRhs = handedMaxExpr
		}
		if instanceLimit != nil {
			maxRhs = instanceLimit
		}
		body.List = append(body.List, &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{t.fieldRef("maxMem")},
			Rhs: []ast.Expr{maxRhs},
		})
		if mem.Limits.Shared {
			body.List = append(body.List, &ast.AssignStmt{
				Tok: token.ASSIGN,
				Lhs: []ast.Expr{t.fieldRef("memShared")},
				Rhs: []ast.Expr{newID("true")},
			})
		}
		// After the shared state: initLinearMemory ties the reservation's
		// release to memSize, which every agent copy shares, and depends on
		// memShared.
		body.List = append(body.List, &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{t.fieldRef("memory")},
			Rhs: []ast.Expr{memRhs},
		})
		sizeArg := ast.Expr(uintLit(minBytesU))
		if memFromArg {
			// The image the caller handed us is already initialized; its
			// grown size travels with it. It must respect the same
			// implementation limit memoryGrow enforces — the coalesced
			// SIMD bounds check is only exact below it. A memory64 uses
			// the mem64 hard cap instead. It must lie inside the
			// allocation: the guest's memory is a part of it.
			capBytes := uint64(wasmMemHardCapBytes)
			if mem.Is64 {
				capBytes = 1 << 48 // mem64HardCap
			}
			sizeArg = newID("memSize")
			body.List = append(body.List, &ast.IfStmt{
				Cond: &ast.BinaryExpr{
					X:  newID("memSize"),
					Op: token.GTR,
					Y:  uintLit(capBytes),
				},
				Body: &ast.BlockStmt{List: []ast.Stmt{
					&ast.ExprStmt{X: &ast.CallExpr{Fun: newID("panic"), Args: []ast.Expr{
						stringLit(fmt.Sprintf("wasm2go: memory size exceeds the implementation limit (%d bytes)", capBytes)),
					}}},
				}},
			})
			body.List = append(body.List, &ast.IfStmt{
				Cond: &ast.BinaryExpr{
					X:  newID("memSize"),
					Op: token.GTR,
					Y:  memLenExpr(),
				},
				Body: &ast.BlockStmt{List: []ast.Stmt{
					&ast.ExprStmt{X: &ast.CallExpr{Fun: newID("panic"), Args: []ast.Expr{
						stringLit("wasm2go: memory size exceeds the memory handed in"),
					}}},
				}},
			})
			// The memory handed in is taken in place where its pages past
			// the memory fault (a mapping of the runtime's), and copied
			// into a reservation of the instance's own otherwise (see
			// adoptCallerMemory).
			body.List = append(body.List, &ast.AssignStmt{
				Tok: token.ASSIGN,
				Lhs: []ast.Expr{t.fieldRef("memory")},
				Rhs: []ast.Expr{&ast.CallExpr{
					Fun:  t.helperRef("adoptCallerMemory"),
					Args: []ast.Expr{newID("m"), newID("memory"), newID("memSize")},
				}},
			})
		}
		body.List = append(body.List, &ast.ExprStmt{X: &ast.CallExpr{
			Fun: &ast.SelectorExpr{
				X:   &ast.SelectorExpr{X: newID("m"), Sel: newID(t.fieldName("memSize"))},
				Sel: newID("Store"),
			},
			Args: []ast.Expr{sizeArg},
		}})
		// Prime the m.M cache so the first load/store doesn't need a
		// special-case "is M still nil" check. memoryGrow's reallocate
		// path keeps M in sync.
		body.List = append(body.List, &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{&ast.SelectorExpr{X: newID("m"), Sel: newID("M")}},
			Rhs: []ast.Expr{&ast.CallExpr{
				Fun: &ast.SelectorExpr{X: newID("unsafe"), Sel: newID("Pointer")},
				Args: []ast.Expr{&ast.CallExpr{
					Fun:  &ast.SelectorExpr{X: newID("unsafe"), Sel: newID("SliceData")},
					Args: []ast.Expr{t.fieldRef("memory")},
				}},
			}},
		})
		t.use("unsafe")
	}
	if linkable {
		own := &ast.BlockStmt{List: slices.Clone(body.List[memoryInit:])}
		body.List = append(body.List[:memoryInit], ifLinked(t.linkMemory(), own))
	}

	body.List = append(body.List, t.makeTables()...)

	// Initialize defined globals from their constant init expressions.
	for i, g := range t.mod.Globals {
		gIdx := int(t.mod.NumImportedGlobals) + i
		if wasm.ReadsGlobal(g.Init) {
			v, err := t.constExpr(g.Init)
			if err != nil {
				return nil, fmt.Errorf("wasm2go: global %d: %w", gIdx, err)
			}
			body.List = append(body.List, &ast.AssignStmt{
				Tok: token.ASSIGN,
				Lhs: []ast.Expr{t.fieldRef(fmt.Sprintf("g%d", gIdx))},
				Rhs: []ast.Expr{v},
			})
			continue
		}
		var rhs ast.Expr
		switch g.Type.Type {
		case wasm.ValI32, wasm.ValI64:
			v, err := evalConstExprI64(g.Init, t.mod)
			if err != nil {
				return nil, fmt.Errorf("wasm2go: global %d: %w", gIdx, err)
			}
			if g.Type.Type == wasm.ValI32 {
				rhs = &ast.CallExpr{Fun: newID("int32"), Args: []ast.Expr{intLit(v)}}
			} else {
				rhs = &ast.CallExpr{Fun: newID("int64"), Args: []ast.Expr{intLit(v)}}
			}
		case wasm.ValF32:
			v, err := wasm.NewInstrReader(g.Init[1:]).ReadF32() // after the opcode of f32.const
			if err != nil {
				return nil, fmt.Errorf("wasm2go: global %d: %w", gIdx, err)
			}
			if math.Float32bits(v) == 0 {
				continue // zero value already correct
			}
			if floatNeedsBitsEmission(float64(v)) {
				t.use("math")
			}
			rhs = goConstF32(v)
		case wasm.ValF64:
			v, err := wasm.NewInstrReader(g.Init[1:]).ReadF64() // after the opcode of f64.const
			if err != nil {
				return nil, fmt.Errorf("wasm2go: global %d: %w", gIdx, err)
			}
			if math.Float64bits(v) == 0 {
				continue // zero value already correct
			}
			if floatNeedsBitsEmission(v) {
				t.use("math")
			}
			rhs = goConstF64(v)
		case wasm.ValFuncref:
			fn, ok := g.InitFunc()
			if !ok {
				continue // null
			}
			rhs = t.funcRef(fn)
		case wasm.ValV128:
			v, err := evalConstExprV128(g.Init)
			if err != nil {
				return nil, fmt.Errorf("wasm2go: global %d: %w", gIdx, err)
			}
			rhs = &ast.CompositeLit{Type: goTypeOf(g.Type.Type), Elts: []ast.Expr{uintLit(v[0]), uintLit(v[1])}}
		default: // an externref begins as null
			continue
		}
		body.List = append(body.List, &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{t.fieldRef(fmt.Sprintf("g%d", gIdx))},
			Rhs: []ast.Expr{rhs},
		})
	}

	// Element segments: populate each table from its const-expr offset.
	body.List = append(body.List, t.initPassiveElements(!memFromArg)...)
	if t.multiPackage && t.plan != nil {
		// Linkname-split mode: distribute slot writes to the chunk that
		// owns each fnIdx. Each chunk emits one or more InitElemSeg_K_b(m)
		// helpers that only reference its own Fn<idx> values (zero linkname
		// forwards from chunk into other chunks). Main calls each helper
		// via linkname forward — bounded by num_chunks × num_batches.
		if err := t.emitShardedElementInit(body, memFromArg); err != nil {
			return nil, err
		}
	} else {
		for i, elem := range t.mod.Elements {
			if elem.Passive {
				continue
			}
			off, err := evalConstExprI64(elem.Offset, t.mod)
			if err != nil {
				return nil, fmt.Errorf("wasm2go: element segment %d: %w", i, err)
			}
			// Element-segment population is HUGE for typical Emscripten output
			// (~17k entries). Inlining all assignments into New() produces a
			// 30k+ line function whose SSA bitmap blows up the Go compiler with
			// "NewBulk too big". Chunk into helper functions of fixed size so
			// each compile unit stays bounded.
			const elemChunkSize = 256
			var chunkDecls []ast.Decl
			nChunks := (len(elem.FuncIdxs) + elemChunkSize - 1) / elemChunkSize
			for c := 0; c < nChunks; c++ {
				start := c * elemChunkSize
				end := start + elemChunkSize
				if end > len(elem.FuncIdxs) {
					end = len(elem.FuncIdxs)
				}
				chunkBody := &ast.BlockStmt{}
				for j := start; j < end; j++ {
					rhs := t.elemExpr(elem.FuncIdxs[j])
					chunkBody.List = append(chunkBody.List, &ast.AssignStmt{
						Tok: token.ASSIGN,
						Lhs: []ast.Expr{&ast.IndexExpr{
							X:     t.tableRef(elem.TableIdx),
							Index: uintLit(uint64(off + int64(j))),
						}},
						Rhs: []ast.Expr{rhs},
					})
				}
				chunkName := fmt.Sprintf("initElem%d_%d", i, c)
				chunkDecls = append(chunkDecls, &ast.FuncDecl{
					Name: newID(chunkName),
					Type: &ast.FuncType{
						Params: &ast.FieldList{List: []*ast.Field{{
							Names: []*ast.Ident{newID("m")},
							Type:  t.moduleType(),
						}}},
					},
					Body: chunkBody,
				})
				body.List = append(body.List, &ast.ExprStmt{X: &ast.CallExpr{
					Fun:  newID(chunkName),
					Args: []ast.Expr{newID("m")},
				}})
			}
			if !memFromArg {
				// Emitted once: building the body a second time (for
				// NewWithMemory) must not redeclare these.
				t.elemInitChunks = append(t.elemInitChunks, chunkDecls...)
			}
		}
	}
	body.List = append(body.List, t.leaveElements()...)

	// Data segments: copy bytes into m.memory at each const-expr offset.
	// When DataSidecar is on, all segments are concatenated into a single
	// `data.bin` file (//go:embed in the output package) and the generated
	// code slices it by offset/length per segment. This avoids producing
	// thousands of tiny sidecar files for wasm modules that emit one
	// segment per string literal.
	//
	// installCalls collects the calls of the copies for InstallDataSegments,
	// emitted with the allocating constructors.
	var installCalls []ast.Stmt
	var linkData []ast.Stmt // the copies into a linked memory
	if len(t.mod.Datas) > 0 && len(t.mod.MemorySpace()) > 0 {
		// A C++→wasm build commonly emits one data segment per symbol —
		// modules can carry tens of thousands. Emitting one copy() per
		// segment bloats the generated code far past what the stripped
		// zero-gaps between them save.
		// Sort the segments by memory offset and coalesce any whose gap
		// is below dataCoalesceGap: the gap is filled with zero bytes in
		// the blob so the run is one contiguous copy. A genuinely large
		// gap (a BSS-style hole) stays a separate copy so the blob does
		// not embed megabytes of zeros.
		const dataCoalesceGap = 1024
		type rawSeg struct {
			memOff uint64
			bytes  []byte
			order  int // among the active segments
		}
		raws := make([]rawSeg, 0, len(t.mod.Datas))
		for i, ds := range t.mod.Datas {
			if ds.Passive {
				continue // becomes a dataSegs view below, not a New()-time copy
			}
			off, err := evalConstExprI64(ds.Offset, t.mod)
			if err != nil {
				return nil, fmt.Errorf("wasm2go: data segment %d: %w", i, err)
			}
			memOff := uint64(off)
			if !t.mod.Memory64() {
				memOff = uint64(uint32(off))
			}
			// An offset past every memory stays one as the least of them,
			// which is an index on a 64-bit host and does not wrap with the
			// length.
			raws = append(raws, rawSeg{memOff: min(memOff, 1<<48+1), bytes: ds.Bytes, order: len(raws)})
		}
		// Seed dataEnd with the active segments' extent. Passive segments are
		// added by memoryInit when the start section installs them; an active
		// one is copied right here, so its end is known now. Emitted even when
		// the memory came from the caller (memFromArg) and the copies below are
		// skipped: the bytes are in that memory already, and dataEnd describes
		// the memory, not the copying.
		if len(raws) > 0 {
			var maxEnd uint64
			for _, r := range raws {
				maxEnd = max(maxEnd, r.memOff+uint64(len(r.bytes)))
			}
			body.List = append(body.List, &ast.AssignStmt{
				Lhs: []ast.Expr{t.fieldRef("dataEnd")},
				Tok: token.ASSIGN,
				Rhs: []ast.Expr{uintLit(maxEnd)},
			})
			// A memory that a segment does not fit traps. One that the caller
			// hands in can be larger than the declared minimum.
			if maxEnd > t.mod.MemorySpace()[0].Limits.Min*65536 {
				trapIfShort := func(size ast.Expr) ast.Stmt {
					return &ast.IfStmt{
						Cond: &ast.BinaryExpr{X: size, Op: token.LSS, Y: uintLit(maxEnd)},
						Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ExprStmt{X: &ast.CallExpr{Fun: t.helperRef("wasm_trap_memory_oob")}}}},
					}
				}
				trap := trapIfShort(&ast.CallExpr{Fun: &ast.SelectorExpr{X: t.fieldRef("memSize"), Sel: newID("Load")}})
				if linkable { // the copies into a linked memory trap
					trap = &ast.IfStmt{
						Cond: &ast.BinaryExpr{X: newID("linked"), Op: token.EQL, Y: newID("nil")},
						Body: &ast.BlockStmt{List: []ast.Stmt{trap}},
					}
				}
				body.List = append(body.List, trap)
				installCalls = append(installCalls, trapIfShort(memLenExpr()))
			}
		}
		// Coalescing reorders writes by offset, which is only safe when
		// no two segments overlap (overlapping active segments must be
		// applied in data-section order). Real C++→wasm output never
		// overlaps; if it does, fall back to one copy per segment.
		sorted := slices.Clone(raws)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i].memOff < sorted[j].memOff })
		overlap := false
		for i := 1; i < len(sorted); i++ {
			if sorted[i].memOff < sorted[i-1].memOff+uint64(len(sorted[i-1].bytes)) {
				overlap = true
				break
			}
		}
		if !overlap {
			raws = sorted
		}
		var concat []byte
		type segLoc struct {
			memOff uint64
			start  int
			length int
		}
		var segs []segLoc
		linked := make([]linkedData, len(raws))
		for i := 0; i < len(raws); {
			spanMemOff := raws[i].memOff
			spanStart := len(concat)
			linked[raws[i].order] = linkedData{raws[i].memOff, blobSpan{len(concat), len(raws[i].bytes)}}
			concat = append(concat, raws[i].bytes...)
			spanEnd := raws[i].memOff + uint64(len(raws[i].bytes))
			j := i + 1
			if !overlap {
				for j < len(raws) {
					gap := raws[j].memOff - spanEnd
					if gap >= dataCoalesceGap {
						break
					}
					concat = append(concat, make([]byte, gap)...)
					linked[raws[j].order] = linkedData{raws[j].memOff, blobSpan{len(concat), len(raws[j].bytes)}}
					concat = append(concat, raws[j].bytes...)
					spanEnd = raws[j].memOff + uint64(len(raws[j].bytes))
					j++
				}
			}
			segs = append(segs, segLoc{memOff: spanMemOff, start: spanStart, length: len(concat) - spanStart})
			i = j
		}
		// Passive segments ride in the same blob, after the active spans.
		// They are NOT copied into memory here — memory.init does that at the
		// guest's request (for LLVM shared-memory output, from the
		// __wasm_init_memory start function, exactly once).
		t.passiveLocs = make(map[int]blobSpan)
		for i, ds := range t.mod.Datas {
			if !ds.Passive {
				continue
			}
			t.passiveLocs[i] = blobSpan{start: len(concat), length: len(ds.Bytes)}
			concat = append(concat, ds.Bytes...)
		}
		t.sidecars["data.bin"] = concat
		blobIdent := newID("wasm2goData_" + sanitizeFilename("data.bin"))
		if linkable && len(linked) > 0 {
			linkData = append(linkData, ifLinked(t.linkData(blobIdent, linked), nil))
		}
		const dataChunkSize = 256
		nChunks := (len(segs) + dataChunkSize - 1) / dataChunkSize
		for c := 0; c < nChunks; c++ {
			start := c * dataChunkSize
			end := start + dataChunkSize
			if end > len(segs) {
				end = len(segs)
			}
			chunkBody := &ast.BlockStmt{}
			for _, s := range segs[start:end] {
				off := ast.Expr(uintLit(s.memOff))
				if s.memOff > math.MaxInt32 {
					off = t.constsIndexExpr(s.memOff) // no constant index on a 32-bit host
				}
				chunkBody.List = append(chunkBody.List, &ast.ExprStmt{X: &ast.CallExpr{
					Fun: newID("copy"),
					Args: []ast.Expr{
						&ast.SliceExpr{
							X:   &ast.SelectorExpr{X: newID("m"), Sel: newID(t.fieldName("memory"))},
							Low: off,
						},
						&ast.SliceExpr{
							X:    blobIdent,
							Low:  uintLit(uint64(s.start)),
							High: uintLit(uint64(s.start + s.length)),
						},
					},
				}})
			}
			chunkName := fmt.Sprintf("initData_%d", c)
			if memFromArg {
				// See above: definitions once, calls per constructor.
				continue
			}
			t.elemInitChunks = append(t.elemInitChunks, &ast.FuncDecl{
				Name: newID(chunkName),
				Type: &ast.FuncType{
					Params: &ast.FieldList{List: []*ast.Field{{
						Names: []*ast.Ident{newID("m")},
						Type:  t.moduleType(),
					}}},
				},
				Body: chunkBody,
			})
			body.List = append(body.List, &ast.ExprStmt{X: &ast.CallExpr{
				Fun:  newID(chunkName),
				Args: []ast.Expr{newID("m")},
			}})
			installCalls = append(installCalls, &ast.ExprStmt{X: &ast.CallExpr{
				Fun:  newID(chunkName),
				Args: []ast.Expr{newID("m")},
			}})
		}
	}
	if mode == newAlloc && len(t.mod.MemorySpace()) > 0 {
		t.elemInitChunks = append(t.elemInitChunks, t.installDataSegmentsFunc(installCalls))
	}

	// Passive data segments: register blob views under their ORIGINAL
	// data-section indices so memory.init can name them. The blob is the same
	// embedded data.bin the active segments use; passive bytes were appended
	// after the active spans by the emission above.
	if t.hasPassiveData() {
		elts := make([]ast.Expr, len(t.mod.Datas))
		for i, ds := range t.mod.Datas {
			if !ds.Passive {
				elts[i] = newID("nil")
				continue
			}
			loc := t.passiveLocs[i]
			elts[i] = &ast.SliceExpr{
				X:    newID("wasm2goData_" + sanitizeFilename("data.bin")),
				Low:  uintLit(uint64(loc.start)),
				High: uintLit(uint64(loc.start + loc.length)),
			}
		}
		body.List = append(body.List, &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{&ast.SelectorExpr{X: newID("m"), Sel: newID(t.fieldName("dataSegs"))}},
			Rhs: []ast.Expr{&ast.CompositeLit{
				Type: &ast.ArrayType{Elt: &ast.ArrayType{Elt: newID("byte")}},
				Elts: elts,
			}},
		})
	}

	// Wire the wasi_thread_start export into the Module so threadSpawn (in
	// base) can launch agents without reaching into this package. The field
	// follows the module's start_arg (threadStart64 for an i64 one, see
	// threadStartArg64), matching the struct declaration.
	if start, ok := t.funcExport("wasi_thread_start"); ok {
		arg64 := t.threadStartArg64()
		threadStartField := "threadStart"
		if arg64 {
			threadStartField = "threadStart64"
		}
		// The export already takes the module as its first parameter, so the
		// function value itself is what goes in the field — a closure over
		// the PRIMARY module here would defeat the per-agent clone that
		// threadSpawn passes in.
		startFn := ast.Expr(t.funcRef(start))
		call := append([]ast.Stmt{
			&ast.ExprStmt{X: t.callFunc(start, []ast.Expr{newID("m"), newID("tid"), newID("arg")})},
		}, t.trapUncaught(start)...)
		if t.opts.StepBudget {
			// An agent's copy of the module starts without the slice of
			// steps the spawning code held: it takes its own (see
			// steps.go.txt), so no step is counted twice.
			call = append([]ast.Stmt{&ast.AssignStmt{
				Tok: token.ASSIGN,
				Lhs: []ast.Expr{t.fieldRef("stepsLeft"), t.fieldRef("stepsSlice")},
				Rhs: []ast.Expr{intLit(0), intLit(0)},
			}}, call...)
			if t.startsThreads() {
				call = append([]ast.Stmt{&ast.DeferStmt{
					Call: &ast.CallExpr{Fun: t.helperRef("stepsThreadEnd"), Args: []ast.Expr{newID("m")}},
				}}, call...)
			}
		}
		if len(call) > 1 {
			argType := "int32"
			if arg64 {
				argType = "int64"
			}
			startFn = &ast.FuncLit{
				Type: &ast.FuncType{Params: &ast.FieldList{List: []*ast.Field{
					{Names: []*ast.Ident{newID("m")}, Type: t.moduleType()},
					{Names: []*ast.Ident{newID("tid")}, Type: newID("int32")},
					{Names: []*ast.Ident{newID("arg")}, Type: newID(argType)},
				}}},
				Body: &ast.BlockStmt{List: call},
			}
		}
		body.List = append(body.List, &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{&ast.SelectorExpr{X: newID("m"), Sel: newID(t.fieldName(threadStartField))}},
			Rhs: []ast.Expr{startFn},
		})
	}

	// Wire what a fork runs (see emitForkModule).
	if entry, ok := t.forkChildExport(); ok {
		child := ast.Expr(t.funcRef(entry))
		if call := t.hostCall(entry, []ast.Expr{newID("m")}); len(call) > 1 {
			child = &ast.FuncLit{
				Type: t.funcSignature(t.mod.FuncTypeOf(entry), true /*withModuleParam*/),
				Body: &ast.BlockStmt{List: call},
			}
		}
		body.List = append(body.List,
			&ast.AssignStmt{Tok: token.ASSIGN, Lhs: []ast.Expr{t.fieldRef("forkChild")}, Rhs: []ast.Expr{child}},
			&ast.AssignStmt{Tok: token.ASSIGN, Lhs: []ast.Expr{t.fieldRef("forkModule")}, Rhs: []ast.Expr{newID("forkModule")}},
		)
	}

	late, err := t.placeLateSegments(mode, linkData)
	if err != nil {
		return nil, err
	}
	body.List = append(body.List, late...)

	// The wasm start section runs at instantiation, before any export is
	// callable. Under LLVM's shared-memory scheme this is __wasm_init_memory:
	// it memory.inits every passive segment exactly once (guarded by an
	// atomic flag) and data.drops them.
	//
	// A snapshot skips it, and must: the snapshot was taken from an instance
	// that already ran it, so the flag it guards itself with is set in the
	// snapshotted memory and a second run would trap on it. Everything the
	// start section does is in the snapshot already.
	if t.mod.Start != nil && mode != newFromSnapshot {
		body.List = append(body.List, t.hostCall(*t.mod.Start, []ast.Expr{newID("m")})...)
	}

	// A snapshot's globals are as load-bearing as its memory: the guest's TLS
	// base, its shadow-stack pointer, anything else the initialization moved
	// off its declared value. They live outside linear memory, so the image
	// cannot carry them — the caller passes them alongside it.
	if mode == newFromSnapshot {
		body.List = append(body.List, &ast.ExprStmt{X: &ast.CallExpr{
			Fun:  t.helperRef("restoreGlobals"),
			Args: []ast.Expr{newID("m"), newID("globals")},
		}})
	}

	body.List = append(body.List, &ast.ReturnStmt{Results: []ast.Expr{newID("m")}})

	primary := &ast.FuncDecl{
		Name: newID(primaryName),
		Type: &ast.FuncType{
			Params:  &ast.FieldList{List: params},
			Results: &ast.FieldList{List: []*ast.Field{{Type: t.moduleType()}}},
		},
		Body: body,
	}
	if memFromArg {
		// NewWithMemory only: the delegators (New / NewWithWASI) exist to
		// pick an allocation for the caller, and this variant's caller has
		// already made that choice.
		names := func(params []*ast.Field) []ast.Expr {
			var out []ast.Expr
			for _, f := range params {
				out = append(out, f.Names[0])
			}
			return out
		}
		// exported returns the constructor name, which calls the primary one.
		exported := func(name string, params []*ast.Field, args []ast.Expr) ast.Decl {
			return &ast.FuncDecl{
				Name: newID(name),
				Type: &ast.FuncType{
					Params:  &ast.FieldList{List: params},
					Results: &ast.FieldList{List: []*ast.Field{{Type: t.moduleType()}}},
				},
				Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{
					&ast.CallExpr{Fun: newID(primaryName), Args: args},
				}}}},
			}
		}
		given := params[:len(params)-1]
		switch {
		case primaryName == "newFromSnapshotLimit":
			return []ast.Decl{primary, exported("NewFromSnapshot", given, append(names(given), memLenExpr()))}, nil
		case linkable:
			return []ast.Decl{
				primary,
				exported("NewWithMemory", given, append(names(given), newID("nil"))),
				// The size, which newWithMemory does not use then, makes a nil
				// memory panic.
				exported("NewWithLinkedMemory", append(slices.Clone(modParams), params[len(given)]),
					append(names(modParams), newID("nil"), &ast.SelectorExpr{X: newID("linked"), Sel: newID("Max")}, newID("linked"))),
			}, nil
		}
		return []ast.Decl{primary}, nil
	}
	if !emitNativeWASIWrapper {
		return []ast.Decl{primary}, nil
	}

	// Build the simple-form `New(env, ...)` that omits the wasi
	// parameter and delegates to NewWithWASI with NewWASI(WASIConfig{})
	// inserted at the wasi position.
	var wrapperParams []*ast.Field
	// In multi-package mode WasiStubs, NewWASI and WASIConfig live in base/;
	// callers outside base reference them through the `base.` prefix.
	defaultWASICall := &ast.CallExpr{Fun: t.baseRef("NewWASI"), Args: []ast.Expr{&ast.CompositeLit{Type: t.baseRef("WASIConfig")}}}
	wrapperArgs := t.importArgs(defaultWASICall, func(mod string) ast.Expr { return t.importNames.params[mod] })
	for _, mod := range t.importedModules {
		if mod == wasiModule {
			continue
		}
		wrapperParams = append(wrapperParams, &ast.Field{
			Names: []*ast.Ident{t.importNames.params[mod]},
			Type:  t.importIfaceTypeRef(mod),
		})
	}
	wrapperBody := &ast.BlockStmt{List: []ast.Stmt{
		&ast.ReturnStmt{Results: []ast.Expr{&ast.CallExpr{
			Fun:  newID("NewWithWASI"),
			Args: wrapperArgs,
		}}},
	}}
	wrapper := &ast.FuncDecl{
		Doc: &ast.CommentGroup{List: []*ast.Comment{{
			Text: "// New constructs a *Module using NewWASI(WASIConfig{}) for the\n" +
				"// wasi_snapshot_preview1 import, which gives the guest nothing it\n" +
				"// is not configured with. Use NewWithWASI to plug in another\n" +
				"// configuration (NewWASI(HostWASIConfig()), ...) or implementation.",
		}}},
		Name: newID("New"),
		Type: &ast.FuncType{
			Params:  &ast.FieldList{List: wrapperParams},
			Results: &ast.FieldList{List: []*ast.Field{{Type: t.moduleType()}}},
		},
		Body: wrapperBody,
	}
	if !emitReserve {
		return []ast.Decl{primary, wrapper}, nil
	}

	// NewWithWASI: thin delegator to NewWithWASIReserve with the default
	// headroom capacity, so existing callers keep the same signature while
	// still benefiting from the zero-copy-grow reservation.
	var reserveFwdArgs []ast.Expr
	for _, mod := range t.importedModules {
		reserveFwdArgs = append(reserveFwdArgs, t.importNames.params[mod])
	}
	reserveArg := uintLit(defaultReserveCap)
	if t.memInstanceLimit() {
		// reserveBytes is the instance's limit too: 0 gives the module's.
		reserveArg = uintLit(0)
	}
	reserveFwdArgs = append(reserveFwdArgs, reserveArg)
	newWithWASI := &ast.FuncDecl{
		Doc: &ast.CommentGroup{List: []*ast.Comment{{
			Text: "// NewWithWASI constructs a *Module with a custom\n" +
				"// wasi_snapshot_preview1 implementation and a default initial\n" +
				"// linear-memory reservation. Use NewWithWASIReserve to pre-size\n" +
				"// the reservation (e.g. to cover an interpreter's whole boot and\n" +
				"// avoid reallocating/copying linear memory on the first grow).",
		}}},
		Name: newID("NewWithWASI"),
		Type: &ast.FuncType{
			Params:  &ast.FieldList{List: modParams},
			Results: &ast.FieldList{List: []*ast.Field{{Type: t.moduleType()}}},
		},
		Body: &ast.BlockStmt{List: []ast.Stmt{
			&ast.ReturnStmt{Results: []ast.Expr{&ast.CallExpr{
				Fun:  newID("NewWithWASIReserve"),
				Args: reserveFwdArgs,
			}}},
		}},
	}
	return []ast.Decl{primary, newWithWASI, wrapper}, nil
}

// emitDefinedFunctions emits one Go function per defined wasm function.
// Function names are capitalized in multi-package mode so chunks can call
// across packages. For void-return functions whose body matches the
// "switch dispatcher" pattern (a single big switch where each case is just
// `goto LeN` and the LeN sections are independent), the body is split
// into per-case sub-functions plus a small parent dispatcher. This
// collapses the SSA-memory-per-function term that otherwise dominates
// compile RSS for Emscripten-built wasm.
//
// Any per-function SSA failure surfaces as a hard error; the legacy
// direct-opcode compiler that used to back-stop SSA gaps is gone, so
// callers must either extend SSA or stop building until the unsupported
// opcode is added.
func (t *translator) emitDefinedFunctions() ([]ast.Decl, error) {
	out := make([]ast.Decl, 0, len(t.mod.Functions))
	for i := range t.mod.Functions {
		funcIdx := t.mod.NumImportedFuncs + uint32(i)
		if !t.funcReachable(funcIdx) {
			continue // dead function — dropped by whole-function DCE
		}
		decls, err := t.emitOneDefinedFunction(funcIdx)
		if err != nil {
			return nil, err
		}
		out = append(out, decls...)
	}
	return out, nil
}

// emitOneDefinedFunction compiles a single defined function and returns its
// FuncDecl, plus any dispatch-split sub-functions. In multi-package mode the
// caller is expected to set t.currentChunk to the chunk index that owns this
// function before calling, so the function body's call/helper references
// emit with the correct package qualifier.
//
// An SSA-side failure (unsupported opcode, verify mismatch, emit error) is
// returned as a wrapped error that includes the function index and name;
// the lower-level error already carries the opcode that failed.
func (t *translator) emitOneDefinedFunction(funcIdx uint32) ([]ast.Decl, error) {
	localIdx := funcIdx - t.mod.NumImportedFuncs
	fn := t.mod.Functions[localIdx]
	ft := t.mod.Types[fn.TypeIdx]
	body, err := t.compileBodyViaSSA(funcIdx)
	if err != nil {
		return nil, fmt.Errorf("ssa: function %d (%s): %w", funcIdx, t.funcName(funcIdx), err)
	}
	fnName := t.funcName(funcIdx)
	// NOTE: the dispatcher-splitter previously fired here on the
	// legacy compiler's switch-shape br_table emission. The SSA
	// pipeline emits br_table as a chain of equality-If blocks, which
	// the splitter does not yet recognise, so this is a no-op until
	// that gap is closed (either by emitting a Go switch from the
	// chain or by introducing a BlockSwitch SSA op).
	fd := &ast.FuncDecl{
		Name: newID(fnName),
		Type: t.funcSignature(ft, true /*withModuleParam*/),
		Body: body,
	}
	body.List = append(t.tailPrologue(funcIdx), body.List...)
	if t.goBodies[funcIdx] && !t.opts.PureOnly {
		// gc must not copy the call that needs a Go body into a function
		// that the asm bundle transforms.
		fd.Doc = &ast.CommentGroup{List: []*ast.Comment{{Text: "//go:noinline"}}}
	}
	t.nameLocals(fd)
	out := []ast.Decl{fd}
	outlined, err := t.emitOutlinedDecls()
	if err != nil {
		return nil, fmt.Errorf("ssa: function %d (%s): %w", funcIdx, fnName, err)
	}
	out = append(out, outlined...)
	t.recordLines(out)
	return out, nil
}

// compileBodyViaSSA runs the SSA pipeline end-to-end for a single
// function: lowering → optimization → verify → emit. Any failure at any
// stage is returned to the caller; there is no legacy fallback, so an
// unsupported wasm feature surfaces as a hard build error instead of
// quietly degrading to a non-SSA codegen path.
//
// Optimization pipeline, run to a fixpoint:
//
//	ConstProp  — fold constant arithmetic / comparisons
//	BranchFold — turn If(const) into an unconditional jump
//	Simplify   — copy propagation + trivial-phi elimination
//	CSE        — merge duplicate pure subexpressions
//	DCE        — drop values with no users and no side effect
//
// then Compact sweeps the values marked dead. The before/after live-
// value counts feed the optimization metrics.
// memoryIsShared reports whether this module's linear memory is declared
// shared (threads proposal, limits flag 0x02) — as a defined memory or an
// imported one. Memory-optimization passes that assume single-writer
// semantics must be skipped for such modules.
func (t *translator) memoryIsShared() bool {
	for _, m := range t.mod.MemorySpace() {
		if m.Limits.Shared {
			return true
		}
	}
	for _, imp := range t.mod.Imports {
		if imp.Kind == wasm.ImportMemory && imp.Memory.Limits.Shared {
			return true
		}
	}
	return false
}

func (t *translator) compileBodyViaSSA(funcIdx uint32) (body *ast.BlockStmt, err error) {
	defer defect.Recover(&err) // here, too, for an error that names the function
	ssaFn, err := lower.LowerFunction(t.mod, funcIdx, t.funcName(funcIdx), t.throwSet)
	if err != nil {
		return nil, err
	}
	insBefore := ssa.CountValues(ssaFn)
	// MemOpt (redundant-load elimination + store-to-load forwarding) is
	// UNSOUND on a shared linear memory: it assumes this agent is the only
	// writer between two accesses, but the threads proposal lets another
	// agent store to the same address at any point. wasm2go's non-atomic
	// loads deliberately re-read memory on every access so a peer's store
	// stays visible (see emitMemLoadExpr); eliding or forwarding a load
	// would drop that read. Disable the pass whole-module when the memory
	// is shared. (Atomic ops are OpAtomicCall — MemOpt already treats them
	// as barriers and never touches them.)
	memOptOK := !t.memoryIsShared()
	// SIMD loop unrolling runs BEFORE the fixpoint so its cloned
	// pointer-bump chains constant-fold and the bounds/window passes
	// see the unrolled straight-line body. OPT-IN via Options.SIMDUnroll:
	// the guard CFG it builds still pushes hot functions from the
	// structured emitter to the goto form, whose flattened statements
	// defeat tree fusion — a net loss until the structurer accepts the
	// shape.
	if k := t.opts.SIMDUnroll; k >= 2 && !t.accessesHaveLines() {
		if k > 8 {
			k = 8
		}
		pass.UnrollSimdLoops(ssaFn, k, t.mod.Memory64())
	}
	const optFixpointCap = 8
	fixpointReached := false
	for i := 0; i < optFixpointCap; i++ {
		changed := false
		if pass.ConstProp(ssaFn) {
			changed = true
		}
		if pass.BranchFold(ssaFn) {
			changed = true
		}
		if pass.ReassocConstAdds(ssaFn, t.mod.Memory64()) {
			changed = true
		}
		if pass.Simplify(ssaFn) {
			changed = true
		}
		if pass.FoldCondMaskPhi(ssaFn) {
			changed = true
		}
		if pass.CSE(ssaFn) {
			changed = true
		}
		if memOptOK && pass.MemOpt(ssaFn) {
			changed = true
		}
		if pass.DCE(ssaFn) {
			changed = true
		}
		if !changed {
			fixpointReached = true
			break
		}
	}
	if !fixpointReached {
		// The fixpoint cap is generous; hitting it almost always means
		// a pass is oscillating, so surface a warning rather than
		// silently shipping a sub-optimal SSA. Cosmetic — the body
		// emits correctly either way.
		fmt.Fprintf(os.Stderr, "wasm2go: SSA fixpoint cap reached at function %s\n", t.funcName(funcIdx))
	}
	// Bounds-check coalescing for v128 load groups. After the fixpoint
	// so the address expressions it groups on are in their final
	// constant-folded shape. The coalesced check is exact
	// only while memSize stays below the wasmMemHardCap margin under
	// 2^32 (see the helper's doc); growth is capped there by
	// memoryGrow, but a module whose declared MINIMUM already exceeds
	// the cap would start out past it, so such modules keep per-load
	// checks.
	if t.simdBoundsMemOK() && !t.accessesHaveLines() && pass.CoalesceSimdBounds(ssaFn) {
		if t.mod.Memory64() {
			t.useHelper("simd_m64_v128_load_rng")
			t.useHelper("simd_m64_v128_load_nc")
		} else {
			t.useHelper("simd_v128_load_rng")
			t.useHelper("simd_v128_load_nc")
		}
	}
	// f16 table-gather idiom -> pure lane conversion (bit-exact only
	// against a verified IEEE table; see pass.RecognizeF16Gather).
	if !t.accessesHaveLines() && pass.RecognizeF16Gather(ssaFn, t.f16TableOK) {
		pass.DCE(ssaFn)
	}
	// f16 store-side idiom -> one packed conversion per four lanes
	// (bit-exact: the packed op reproduces the idiom's rounding and
	// NaN forcing; see pass.RecognizeF16Store). Default ON since the
	// empty-diamond fold below landed: the rewrite alone measured a
	// ~2% tg regression (the emptied NaN-select diamonds kept
	// evaluating their conditions), and folding them flips it to a
	// measured ~1% gain on the largest integration module.
	// The f16 store-side idiom chain runs at both pointer widths: the
	// value-side recognition and diamond folding are width-neutral,
	// the store-merge walks Add64 chains, and the fused cvt+store op
	// takes the module's own address width (simd_m64_* on memory64).
	if !t.accessesHaveLines() && pass.RecognizeF16Store(ssaFn) {
		pass.DCE(ssaFn)
	}
	// Idiom rewrites above delete the phis that justified their branch
	// diamonds; fold the emptied control structure so the conditions
	// die too. Fixpoint with DCE: an inner fold empties the enclosing
	// arm for the next round.
	for pass.FoldEmptyDiamonds(ssaFn) {
		pass.DCE(ssaFn)
	}
	// With the diamonds gone the packed store groups sit on straight
	// lines; collapse each into one 64-bit store of the packed word,
	// then fuse the conversion INTO the store so both ride inside the
	// fused region (no vector -> GPR-pair round trip at the boundary).
	if pass.MergeF16Stores(ssaFn) {
		pass.DCE(ssaFn)
	}
	pass.FuseF16CvtStores(ssaFn, t.mod.Memory64())
	pass.ComputeMasks(ssaFn)
	pass.HideMemAddends(ssaFn, int64(largeConstThreshold))
	pass.HideKnownAddresses(ssaFn, t.mod.Memory64(), largeConstThreshold, constAddrThreshold)
	pass.DCE(ssaFn)
	ssa.Compact(ssaFn)
	t.curOutlineFunc = funcIdx
	if err := t.maybeOutline(ssaFn); err != nil {
		return nil, fmt.Errorf("outline: %w", err)
	}
	insAfter := ssa.CountValues(ssaFn)
	// A pass bug that produced a malformed CFG must not reach emit;
	// surface the verify failure so the SSA bug is fixed at its source.
	if err := ssa.Verify(ssaFn); err != nil {
		return nil, fmt.Errorf("%w: post-opt verify: %w", lower.ErrSSAUnsupported, err)
	}
	if len(ssa.BackEdges(ssaFn)) > 0 || slices.ContainsFunc(ssaFn.Blocks, func(b *ssa.Block) bool {
		return slices.ContainsFunc(b.Values, func(v *ssa.Value) bool { return v.Type == ssa.TypeV128 })
	}) {
		// What the asm bundle does better than the Go compiler is worth more than
		// a wrapper here: vectors, and conversions to half floats in a loop.
		delete(t.goBodies, funcIdx)
	}
	for _, b := range ssaFn.Blocks {
		if slices.ContainsFunc(b.Values, func(v *ssa.Value) bool {
			return v.NeedsGoBody() || v.Op == ssa.OpCallIndirect && t.callsOthers()
		}) {
			t.goBodies[funcIdx] = true
		}
	}
	if ft := t.mod.FuncTypeOf(funcIdx); slices.ContainsFunc(slices.Concat(ft.Params, ft.Results), wasm.ValType.IsRef) {
		t.goBodies[funcIdx] = true
	}
	if lower.TailCallsOf(t.mod).Cycle[funcIdx-t.mod.NumImportedFuncs] != 0 {
		t.goBodies[funcIdx] = true // it calls the loop of the recorded calls
	}
	if body, err = newSSAEmitter(t).emitFuncBody(ssaFn); err != nil {
		return nil, fmt.Errorf("%w: emit: %w", lower.ErrSSAUnsupported, err)
	}
	if t.memMetrics != nil {
		t.memMetrics.AddOpt(insBefore, insAfter)
	}
	// Memory-promotion observability: classify this function's memory accesses
	// (frame / rodata / slab) and fold the counts into the module-wide
	// metrics.
	if t.memMetrics != nil {
		t.memMetrics.Add(ssaFn, ssa.ClassifyMemory(ssaFn))
	}
	if err := t.addVectorAsm(ssaFn, funcIdx); err != nil {
		return nil, err
	}
	return body, nil
}

// reportMemMetrics writes the memory-promotion report, and its summary to
// stderr, once codegen has finished, if a report is asked for. Called by each
// translate* path.
func (t *translator) reportMemMetrics() error {
	if t.memMetrics == nil {
		return nil
	}
	fmt.Fprint(os.Stderr, "\n"+t.memMetrics.Summary())
	// Surface the worst-offender functions so the user knows where the
	// un-promoted traffic concentrates.
	top := t.memMetrics.TopSlabFunctions(5)
	if len(top) > 0 && top[0].Slab > 0 {
		fmt.Fprintln(os.Stderr, "  top un-promoted functions:")
		for _, r := range top {
			if r.Slab == 0 {
				break
			}
			fmt.Fprintf(os.Stderr, "    %-28s slab=%-6d frame=%-5d total=%d\n",
				r.Name, r.Slab, r.Frame, r.Total)
		}
	}
	fmt.Fprintln(os.Stderr)

	data, err := t.memMetrics.JSON()
	if err != nil {
		return fmt.Errorf("promotion report: %w", err)
	}
	if err := os.WriteFile(t.opts.PromotionReportPath, data, 0644); err != nil {
		return fmt.Errorf("promotion report: %w", err)
	}
	return nil
}

// parseBulkExportName recognises the bulk-dispatch export naming
// convention `<prefix><svc>_<mt>` where svc and mt are decimal integers.
// The prefix is configured by Options.BulkExportPrefix; when empty no
// export is treated as bulk. Returns (svc, mt, true) on a match.
func parseBulkExportName(name, prefix string) (int32, int32, bool) {
	if prefix == "" || !strings.HasPrefix(name, prefix) {
		return 0, 0, false
	}
	rest := name[len(prefix):]
	sep := -1
	for i, c := range rest {
		if c == '_' {
			sep = i
			break
		}
		if c < '0' || c > '9' {
			return 0, 0, false
		}
	}
	if sep <= 0 || sep == len(rest)-1 {
		return 0, 0, false
	}
	svcStr := rest[:sep]
	mtStr := rest[sep+1:]
	for _, c := range mtStr {
		if c < '0' || c > '9' {
			return 0, 0, false
		}
	}
	svc, err := strconv.ParseInt(svcStr, 10, 32)
	if err != nil || svc < 0 {
		return 0, 0, false
	}
	mt, err := strconv.ParseInt(mtStr, 10, 32)
	if err != nil || mt < 0 {
		return 0, 0, false
	}
	return int32(svc), int32(mt), true
}

// wexpEntry records one (svc, mt) bulk-dispatched export and the wasm
// function it forwards to.
type wexpEntry struct {
	svc, mt   int32
	funcIndex uint32
}

// shardInitElemName returns the per-(chunk, batch) element-segment init
// helper name.
func shardInitElemName(chunkIdx, batch int) string {
	return fmt.Sprintf("InitElemSeg_%d_%d", chunkIdx, batch)
}

// emitShardedElementInit populates the New() body with calls to per-chunk
// element-segment init helpers and attaches the helpers to their owning
// chunk's file. Each helper writes only slots whose underlying funcIdx is
// owned by the same chunk — bare Fn<idx> references inside the helper need
// no linkname forwards. Slots of imported functions (see funcRef) and null
// ones are written by helpers of the main package, initElemImports_<b>.
//
// initBody is the statement list of New()'s body; helper-call statements
// are appended in chunk-order, batch-order.
// defsEmitted: the constructor body is built twice (New* and NewWithMemory),
// and the per-chunk InitElemSeg_* helpers must be DEFINED once while both
// bodies CALL them. The element segments populate the function table — a Go
// slice, not linear memory — so even an instance whose memory came from the
// shared image has to run them.
func (t *translator) emitShardedElementInit(initBody *ast.BlockStmt, defsEmitted bool) error {
	// Per-chunk slot writes: chunkIdx -> []slotWrite (one entry per slot
	// whose funcIdx is owned by that chunk).
	type tableSlot struct {
		table uint32
		slot  int64
	}
	type slotWrite struct {
		tableSlot
		funcIdx uint32
	}
	var all []slotWrite
	last := map[tableSlot]int{} // the last write of a slot
	for i, elem := range t.mod.Elements {
		if elem.Passive {
			continue
		}
		off, err := evalConstExprI64(elem.Offset, t.mod)
		if err != nil {
			return fmt.Errorf("wasm2go: element segment %d: %w", i, err)
		}
		for j, fnIdx := range elem.FuncIdxs {
			at := tableSlot{table: elem.TableIdx, slot: off + int64(j)}
			last[at] = len(all)
			all = append(all, slotWrite{at, fnIdx})
		}
	}
	byChunk := map[int][]slotWrite{}
	for i, w := range all {
		if last[w.tableSlot] != i {
			continue // the chunks do not write in the segments' order
		}
		ck, ok := t.plan.FuncToChunk[w.funcIdx]
		if w.funcIdx < t.mod.NumImportedFuncs || w.funcIdx == wasm.NullElem {
			ck, ok = chunkMain, true
		}
		if !ok {
			return fmt.Errorf("table %d slot %d: fn%d has no owning chunk", w.table, w.slot, w.funcIdx)
		}
		byChunk[ck] = append(byChunk[ck], w)
	}

	chunkOrder := make([]int, 0, len(byChunk))
	for k := range byChunk {
		chunkOrder = append(chunkOrder, k)
	}
	sort.Ints(chunkOrder)

	helperSig := &ast.FuncType{
		Params: &ast.FieldList{List: []*ast.Field{{
			Names: []*ast.Ident{newID("m")},
			Type:  t.moduleType(),
		}}},
	}

	const batchSize = 256
	for _, ck := range chunkOrder {
		writes := byChunk[ck]
		nBatches := (len(writes) + batchSize - 1) / batchSize
		for b := 0; b < nBatches; b++ {
			start := b * batchSize
			end := start + batchSize
			if end > len(writes) {
				end = len(writes)
			}
			// Build helper body — runs in chunk context so funcRef returns
			// bare Fn<idx>.
			prev := t.currentChunk
			t.currentChunk = ck
			helperBody := &ast.BlockStmt{}
			for _, sw := range writes[start:end] {
				helperBody.List = append(helperBody.List, &ast.AssignStmt{
					Tok: token.ASSIGN,
					Lhs: []ast.Expr{&ast.IndexExpr{
						X:     t.tableRef(sw.table),
						Index: uintLit(uint64(sw.slot)),
					}},
					Rhs: []ast.Expr{t.elemExpr(sw.funcIdx)},
				})
			}
			helperName := shardInitElemName(ck, b)
			if ck == chunkMain {
				helperName = fmt.Sprintf("initElemImports_%d", b)
			}
			if !defsEmitted {
				decl := &ast.FuncDecl{
					Name: newID(helperName),
					Type: helperSig,
					Body: helperBody,
				}
				if ck == chunkMain {
					t.elemInitChunks = append(t.elemInitChunks, decl)
				} else {
					t.addChunkExtraDecl(ck, decl)
					t.registerLinknameSymbol(-1, helperName, ck, helperSig)
				}
			}
			t.currentChunk = prev

			// The CALL goes into every constructor body; the definition above
			// is emitted once (see the doc comment).
			initBody.List = append(initBody.List, &ast.ExprStmt{X: &ast.CallExpr{
				Fun:  newID(helperName),
				Args: []ast.Expr{newID("m")},
			}})
		}
	}
	return nil
}

// buildSafeInvokeBody constructs the body statements that wrap a single
// `packed = <callExpr>` line with global-snapshot save/restore and a
// recover-into-err defer. Used by emitOneExportFunc to inline the same
// trap-recovery sequence that the historical safeInvokeWrap helper
// implemented, but without the closure + extra Go call frame: each
// per-export Inv_<svc>_<mt> now contains the snapshot+defer+call+return
// directly, so the bulk-dispatch → Inv → asm path drops two Go frames
// (the closure and the wrapper) plus the closure allocation per call.
//
// The emitted shape is:
//
//	savedG0 := m.G0   // and every other mutable global
//	defer func() {
//	    if r := recover(); r != nil { m.G0 = savedG0; ...; err = ... }
//	}()
//	packed = <callExpr>
//	<trap>            // see trapUncaught
//	return
func (t *translator) buildSafeInvokeBody(callExpr ast.Expr, trap []ast.Stmt) []ast.Stmt {
	t.use("fmt")
	stmts := t.panicOnFaultStmts()
	saved := func(idx uint32) ast.Expr { return newID(fmt.Sprintf("savedG%d", idx)) }
	mutable := t.mutableGlobals()
	for _, idx := range mutable {
		stmts = append(stmts, &ast.AssignStmt{
			Tok: token.DEFINE,
			Lhs: []ast.Expr{saved(idx)},
			Rhs: []ast.Expr{t.globalRef(idx)},
		})
	}
	recoverBody := &ast.BlockStmt{}
	recoverBody.List = append(recoverBody.List, &ast.AssignStmt{
		Tok: token.DEFINE,
		Lhs: []ast.Expr{newID("r")},
		Rhs: []ast.Expr{&ast.CallExpr{Fun: newID("recover")}},
	})
	ifBody := &ast.BlockStmt{}
	if t.guardsLinearMemory() {
		// r = memoryAccessTrap(m, r): a fault in the linear-memory
		// reservation is the guest's out-of-bounds access.
		ifBody.List = append(ifBody.List, &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{newID("r")},
			Rhs: []ast.Expr{&ast.CallExpr{
				Fun:  t.helperRef("memoryAccessTrap"),
				Args: []ast.Expr{newID("m"), newID("r")},
			}},
		})
	}
	for _, idx := range mutable {
		ifBody.List = append(ifBody.List, &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{t.globalRef(idx)},
			Rhs: []ast.Expr{saved(idx)},
		})
	}
	// Preserve the recovered value's error chain: a *WasiExitError from
	// proc_exit (or any other error-typed panic) is wrapped with %w so the
	// caller's errors.As/Is still reach it through the "wasm trap:" prefix;
	// non-error panic values keep the plain %v formatting.
	trapErrf := func(verb string, arg ast.Expr) *ast.AssignStmt {
		return &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{newID("err")},
			Rhs: []ast.Expr{&ast.CallExpr{
				Fun:  &ast.SelectorExpr{X: newID("fmt"), Sel: newID("Errorf")},
				Args: []ast.Expr{stringLit("wasm trap: " + verb), arg},
			}},
		}
	}
	ifBody.List = append(ifBody.List, &ast.IfStmt{
		Init: &ast.AssignStmt{
			Tok: token.DEFINE,
			Lhs: []ast.Expr{newID("trapErr"), newID("trapIsErr")},
			Rhs: []ast.Expr{&ast.TypeAssertExpr{X: newID("r"), Type: newID("error")}},
		},
		Cond: newID("trapIsErr"),
		Body: &ast.BlockStmt{List: []ast.Stmt{trapErrf("%w", newID("trapErr"))}},
		Else: &ast.BlockStmt{List: []ast.Stmt{trapErrf("%v", newID("r"))}},
	})
	recoverBody.List = append(recoverBody.List, &ast.IfStmt{
		Cond: &ast.BinaryExpr{X: newID("r"), Op: token.NEQ, Y: newID("nil")},
		Body: ifBody,
	})
	stmts = append(stmts, &ast.DeferStmt{Call: &ast.CallExpr{Fun: &ast.FuncLit{
		Type: &ast.FuncType{Params: &ast.FieldList{}},
		Body: recoverBody,
	}}})
	stmts = append(stmts, &ast.AssignStmt{
		Tok: token.ASSIGN,
		Lhs: []ast.Expr{newID("packed")},
		Rhs: []ast.Expr{callExpr},
	})
	stmts = append(stmts, trap...)
	stmts = append(stmts, &ast.ReturnStmt{})
	return stmts
}

// hostCall returns the statements that end a function that the host calls
// with a call of the guest's function funcIdx, whose results it returns.
func (t *translator) hostCall(funcIdx uint32, args []ast.Expr) []ast.Stmt {
	call, ft := t.callFunc(funcIdx, args), t.mod.FuncTypeOf(funcIdx)
	trap, leave := t.trapUncaught(funcIdx), t.leave
	if funcIdx < t.mod.NumImportedFuncs && len(ft.Results) > 0 { // a funcref is one of others already
		if trap == nil {
			return []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{call}}}
		}
		leave = func(e ast.Expr, _ wasm.ValType) ast.Expr { return e }
	}
	return returnCall(call, ft, trap, leave)
}

// trapUncaught returns the statement that follows a call of the function
// funcIdx by the host, where an exception that leaves the function traps
// (trapPending). Nil for a function that no exception leaves. What an imported
// one throws is a pending exception here too if the instance takes it.
func (t *translator) trapUncaught(funcIdx uint32) []ast.Stmt {
	if t.excSlots == 0 || !t.throwSet.MayThrow(funcIdx) {
		return nil
	}
	return []ast.Stmt{t.trapPending()}
}

// trapPending returns the statement
//
//	if m.excPending != 0 {
//		m.excPending = 0
//		panic("wasm: uncaught exception")
//	}
//
// The panic has the exception if the module shares a tag with others.
func (t *translator) trapPending() ast.Stmt {
	var trap ast.Expr = stringLit("wasm: uncaught exception")
	if t.mod.SharesTags() {
		trap = &ast.CallExpr{Fun: t.helperRef("pendingException"), Args: []ast.Expr{newID("m")}}
	}
	return &ast.IfStmt{
		Cond: &ast.BinaryExpr{X: t.fieldRef("excPending"), Op: token.NEQ, Y: intLit(0)},
		Body: &ast.BlockStmt{List: []ast.Stmt{
			&ast.AssignStmt{Tok: token.ASSIGN, Lhs: []ast.Expr{t.fieldRef("excPending")}, Rhs: []ast.Expr{intLit(0)}},
			&ast.ExprStmt{X: &ast.CallExpr{Fun: newID("panic"), Args: []ast.Expr{trap}}},
		}},
	}
}

// guardsLinearMemory reports whether the module has a linear memory, which
// the constructors place in a guarded reservation.
func (t *translator) guardsLinearMemory() bool {
	return len(t.mod.MemorySpace()) > 0
}

// panicOnFaultStmts returns the entry-point preamble
//
//	defer setPanicOnFault(setPanicOnFault(true))
//
// for a module with a guarded memory: a guest access outside its memory
// faults in the guard reservation, and this makes that fault a recoverable
// panic on the calling goroutine instead of a fatal error, restoring the
// caller's setting on return. Nil otherwise.
func (t *translator) panicOnFaultStmts() []ast.Stmt {
	if !t.guardsLinearMemory() {
		return nil
	}
	set := func(arg ast.Expr) *ast.CallExpr {
		return &ast.CallExpr{Fun: t.helperRef("setPanicOnFault"), Args: []ast.Expr{arg}}
	}
	return []ast.Stmt{&ast.DeferStmt{Call: set(set(newID("true")))}}
}

// propagatingEntryStmts returns the preamble of an entry point that lets a
// trap reach its caller as a panic (the direct export wrappers, the
// constructors that run the start section):
//
//	defer func(old bool) {
//		setPanicOnFault(old)
//		if r := recover(); r != nil {
//			panic(memoryAccessTrap(m, r))
//		}
//	}(setPanicOnFault(true))
//
// One deferred call restores the caller's SetPanicOnFault setting and
// re-raises a fault in the linear-memory reservation as the out-of-bounds
// trap; its reference to m keeps the Module — and so the memory the guest is
// running in — reachable for the whole call. Nil for a module without a
// guarded memory.
func (t *translator) propagatingEntryStmts() []ast.Stmt {
	if !t.guardsLinearMemory() {
		return nil
	}
	set := func(arg ast.Expr) *ast.CallExpr {
		return &ast.CallExpr{Fun: t.helperRef("setPanicOnFault"), Args: []ast.Expr{arg}}
	}
	repanic := &ast.IfStmt{
		Init: &ast.AssignStmt{
			Tok: token.DEFINE,
			Lhs: []ast.Expr{newID("r")},
			Rhs: []ast.Expr{&ast.CallExpr{Fun: newID("recover")}},
		},
		Cond: &ast.BinaryExpr{X: newID("r"), Op: token.NEQ, Y: newID("nil")},
		Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ExprStmt{X: &ast.CallExpr{
			Fun: newID("panic"),
			Args: []ast.Expr{&ast.CallExpr{
				Fun:  t.helperRef("memoryAccessTrap"),
				Args: []ast.Expr{newID("m"), newID("r")},
			}},
		}}}},
	}
	return []ast.Stmt{&ast.DeferStmt{Call: &ast.CallExpr{
		Fun: &ast.FuncLit{
			Type: &ast.FuncType{Params: &ast.FieldList{List: []*ast.Field{{
				Names: []*ast.Ident{newID("old")},
				Type:  newID("bool"),
			}}}},
			Body: &ast.BlockStmt{List: []ast.Stmt{
				&ast.ExprStmt{X: set(newID("old"))},
				repanic,
			}},
		},
		Args: []ast.Expr{set(newID("true"))},
	}}}
}

// emitOneExportFunc emits one standalone dispatch function for a single
// bulk-dispatch export:
//
//	func Inv_<svc>_<mt>(m *Module, l0, l1 int32) (packed int64, err error) {
//	    savedG0 := m.G0   // and every other mutable global
//	    defer func() {
//	        if r := recover(); r != nil { m.G0 = savedG0; err = ... }
//	    }()
//	    packed = FnN(m, l0, l1)
//	    return
//	}
//
// The snapshot+defer+call sequence is inlined per-Inv (rather than
// routed through a shared safeInvokeWrap helper that took a closure)
// so the dispatch path is two Go frames + one closure allocation
// shorter per bulk-dispatch call: the closure that captured
// (m, l0, l1) and the safeInvokeWrap frame itself are both gone.
// Each Inv_*
// remains independently DCE-able because the FnN call is still
// only reachable through its own function body.
func (t *translator) emitOneExportFunc(w wexpEntry) ast.Decl {
	call := t.callFunc(w.funcIndex, []ast.Expr{newID("m"), newID("l0"), newID("l1")})
	body := &ast.BlockStmt{List: t.buildSafeInvokeBody(call, t.trapUncaught(w.funcIndex))}
	// The (req_ptr, req_len) pair is pointer-width: i32 on wasm32, i64
	// on a memory64 module (a C export declares them void*/size_t).
	ptrType := "int32"
	if t.mod.Memory64() {
		ptrType = "int64"
	}
	params := &ast.FieldList{List: []*ast.Field{
		{Names: []*ast.Ident{newID("m")}, Type: t.moduleType()},
		{Names: []*ast.Ident{newID("l0"), newID("l1")}, Type: newID(ptrType)},
	}}
	results := &ast.FieldList{List: []*ast.Field{
		{Names: []*ast.Ident{newID("packed")}, Type: newID("int64")},
		{Names: []*ast.Ident{newID("err")}, Type: newID("error")},
	}}
	return &ast.FuncDecl{
		Name: newID(fmt.Sprintf("Inv_%d_%d", w.svc, w.mt)),
		Type: &ast.FuncType{Params: params, Results: results},
		Body: body,
	}
}

// emitExportWrappers emits *Module methods for wasm exports. It returns
// those that nameExports has to name yet, and all.
//
// Exports whose names do not match Options.BulkExportPrefix get one
// direct method each (e.g. `Initialize`, `WasmAlloc`, `WasmFree`).
//
// Exports that do match the bulk-export naming convention are grouped
// into a single dispatch helper instead of one method each:
//
//	func (m *Module) InvokeExport(svc, mt int32, l0, l1 int32) int64
//
// The helper switches on `(svc<<32 | mt)` and tail-calls the
// corresponding fnN. This consolidates a potentially huge wrapper batch
// into one compact function, sidesteps duplicate-method-name risks from
// the export-name mangler, and gives the consumer a single entry point
// keyed by (svc, mt). When Options.PerExportDispatch is true the
// consolidated switch is replaced with one standalone Inv_<svc>_<mt>
// function per bulk export so the linker can prune unused ones.
func (t *translator) emitExportWrappers() ([]exportFunc, []ast.Decl, error) {
	var exports []exportFunc
	var out []ast.Decl
	var wexports []wexpEntry
	var entryExports map[string]bool
	if t.opts.EntryExports != nil {
		entryExports = make(map[string]bool, len(t.opts.EntryExports))
		for _, name := range t.opts.EntryExports {
			entryExports[name] = true
		}
	}
	for _, exp := range t.mod.Exports {
		if (exp.Kind == wasm.ExportGlobal || exp.Kind == wasm.ExportTable || exp.Kind == wasm.ExportTag) && entryExports[exp.Name] {
			decl, err := t.emitExportAccessor(exp)
			if err != nil {
				return nil, nil, err
			}
			exports = append(exports, exportFunc{exp.Name, decl})
			out = append(out, decl)
			continue
		}
		if exp.Kind != wasm.ExportFunc {
			continue
		}
		// Skip exports whose function was dropped by whole-function DCE
		// — emitting a wrapper or dispatch case for a non-existent FnN
		// would not compile.
		if !t.funcReachable(exp.Index) {
			continue
		}
		if svc, mt, ok := parseBulkExportName(exp.Name, t.opts.BulkExportPrefix); ok {
			wexports = append(wexports, wexpEntry{svc: svc, mt: mt, funcIndex: exp.Index})
			continue
		}
		// With an explicit entry-export list, only the listed exports
		// are callable from the host: an export that merely survived
		// dead-function elimination (through the table or a call) gets
		// no wrapper. A module that exports every symbol (one linked
		// with --export-all, for one) would otherwise emit thousands of
		// unused wrappers.
		// The fork child export is a root either way (see EntryExports)
		// and keeps its wrapper with it.
		if entryExports != nil && !entryExports[exp.Name] &&
			(exp.Name != forkChildExportName || !isForkChild(t.mod, exp.Index)) {
			continue
		}
		ft := t.mod.FuncTypeOf(exp.Index)
		imported := exp.Index < t.mod.NumImportedFuncs
		if !imported && hasTypedRef(ft) {
			return nil, nil, fmt.Errorf("wasm2go: export %q: a typed reference as parameter or result is not supported", exp.Name)
		}
		callArgs := []ast.Expr{newID("m")}
		for i, typ := range ft.Params {
			arg := ast.Expr(newID(fmt.Sprintf("l%d", i)))
			if !imported { // else see hostCall
				arg = t.enter(arg, typ)
			}
			callArgs = append(callArgs, arg)
		}

		params := &ast.FieldList{}
		// In multi-package mode the Module type lives in `base` so we can't
		// declare methods on it from main. Emit free functions instead with
		// the receiver as the first parameter.
		var recv *ast.FieldList
		if t.multiPackage {
			params.List = append(params.List, &ast.Field{
				Names: []*ast.Ident{newID("m")},
				Type:  t.moduleType(),
			})
		} else {
			recv = &ast.FieldList{List: []*ast.Field{{
				Names: []*ast.Ident{newID("m")},
				Type:  t.moduleType(),
			}}}
		}
		for i, p := range ft.Params {
			params.List = append(params.List, &ast.Field{
				Names: []*ast.Ident{newID(fmt.Sprintf("l%d", i))},
				Type:  goTypeOf(p),
			})
		}
		var results *ast.FieldList
		if len(ft.Results) > 0 {
			results = &ast.FieldList{}
			for _, r := range ft.Results {
				results.List = append(results.List, &ast.Field{Type: goTypeOf(r)})
			}
		}

		decl := &ast.FuncDecl{
			Recv: recv,
			Name: newID("_"),
			Type: &ast.FuncType{Params: params, Results: results},
			Body: &ast.BlockStmt{List: append(t.propagatingEntryStmts(), t.hostCall(exp.Index, callArgs)...)},
		}
		exports = append(exports, exportFunc{exp.Name, decl})
		out = append(out, decl)
	}
	// Per-export dispatch is always on whenever BulkExportPrefix
	// matched any export — emit one standalone Inv_<svc>_<mt> function
	// per bulk export. Each Inv_* contains its own inlined trap-recovery
	// (no shared safeInvokeWrap helper, no closure allocation) so the
	// dispatch path goes straight Inv_<svc>_<mt> → FnN with no
	// intermediate Go frames. The Go linker drops whichever Inv_* the
	// consumer never calls. The previously-emitted consolidated
	// InvokeExport switch (which kept every bulk export alive against
	// DCE) has no remaining users in the new dispatch codegen and has
	// been removed entirely.
	if len(wexports) > 0 {
		for _, w := range wexports {
			out = append(out, t.emitOneExportFunc(w))
		}
	}

	// Also emit Memory() — method in single-pkg mode, free function in
	// multi-pkg mode (Module lives in `base`, can't add methods from main).
	if len(t.mod.MemorySpace()) > 0 {
		var recv *ast.FieldList
		params := &ast.FieldList{}
		if t.multiPackage {
			params.List = append(params.List, &ast.Field{
				Names: []*ast.Ident{newID("m")},
				Type:  t.moduleType(),
			})
		} else {
			recv = &ast.FieldList{List: []*ast.Field{{
				Names: []*ast.Ident{newID("m")},
				Type:  t.moduleType(),
			}}}
		}
		out = append(out, &ast.FuncDecl{
			Doc: &ast.CommentGroup{List: []*ast.Comment{{
				Text: "// Memory returns the linear memory. A memory in a guarded reservation\n" +
					"// (on 64-bit linux, darwin and windows) lives outside the Go heap, so\n" +
					"// the slice is valid only while m is reachable and its memory has\n" +
					"// not been released.",
			}}},
			Recv: recv,
			Name: newID("Memory"),
			Type: &ast.FuncType{
				Params:  params,
				Results: &ast.FieldList{List: []*ast.Field{{Type: &ast.ArrayType{Elt: newID("byte")}}}},
			},
			Body: &ast.BlockStmt{List: []ast.Stmt{
				&ast.ReturnStmt{Results: []ast.Expr{
					&ast.SelectorExpr{X: newID("m"), Sel: newID(t.fieldName("memory"))},
				}},
			}},
		})

		if t.exportsLinkedMemory() {
			out = append(out, &ast.FuncDecl{
				Doc: &ast.CommentGroup{List: []*ast.Comment{
					{Text: "// LinkedMemory returns the linear memory for an instance of another module"},
					{Text: "// that imports it: the argument of the module's NewWithLinkedMemory."},
				}},
				Recv: recv,
				Name: newID("LinkedMemory"),
				Type: &ast.FuncType{Params: params, Results: &ast.FieldList{List: []*ast.Field{{Type: t.linkedMemoryType()}}}},
				Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{
					&ast.CallExpr{Fun: t.helperRef("memoryLink"), Args: []ast.Expr{newID("m")}},
				}}}},
			})
		}

		pagesType := t.pagesType()
		growParams := &ast.FieldList{List: append(append([]*ast.Field{}, params.List...), &ast.Field{
			Names: []*ast.Ident{newID("pages")},
			Type:  newID(pagesType),
		})}
		out = append(out, &ast.FuncDecl{
			Doc: &ast.CommentGroup{List: []*ast.Comment{
				{Text: "// GrowMemory grows the module's linear memory by pages wasm pages (64 KiB"},
				{Text: "// each), as memory.grow does when the guest executes it, and returns the"},
				{Text: "// previous size in pages, or -1 when the memory cannot grow that far. It is"},
				{Text: "// the embedder's side of memory.grow: a module that imports its memory is"},
				{Text: "// given its size this way before it runs. It must not be called while"},
				{Text: "// guest code runs on another goroutine, unless the memory is shared."},
			}},
			Recv: recv,
			Name: newID("GrowMemory"),
			Type: &ast.FuncType{
				Params:  growParams,
				Results: &ast.FieldList{List: []*ast.Field{{Type: newID(pagesType)}}},
			},
			Body: &ast.BlockStmt{List: []ast.Stmt{
				&ast.ReturnStmt{Results: []ast.Expr{&ast.CallExpr{
					Fun:  t.memoryGrowRef(),
					Args: []ast.Expr{newID("m"), newID("pages")},
				}}},
			}},
		})
		release := []ast.Stmt{
			&ast.ExprStmt{X: &ast.CallExpr{Fun: t.helperRef("releaseMemory"), Args: []ast.Expr{newID("m")}}},
		}
		if t.linksMemory() {
			// The others that have the memory are without one too.
			release = append(release, &ast.ExprStmt{X: &ast.CallExpr{Fun: t.memoryGrowRef(), Args: []ast.Expr{newID("m"), intLit(0)}}})
		}
		out = append(out, &ast.FuncDecl{
			Doc: &ast.CommentGroup{List: []*ast.Comment{
				{Text: "// ReleaseMemory gives back now the address space the runtime reserved for"},
				{Text: "// the module's linear memory (on 64-bit linux, darwin and windows), not when"},
				{Text: "// the garbage collector finds the module unreachable: a process that makes"},
				{Text: "// modules faster than it collects them runs out of address space (windows:"},
				{Text: "// of memory). Nothing may run the module's code or touch its memory any more;"},
				{Text: "// the module is left without a memory. A memory the constructor was handed"},
				{Text: "// stays its caller's to release (UnmapMemory), and a heap memory the"},
				{Text: "// collector's."},
			}},
			Recv: recv,
			Name: newID("ReleaseMemory"),
			Type: &ast.FuncType{Params: params},
			Body: &ast.BlockStmt{List: release},
		})
	}

	return exports, append(out, t.emitLinkTags()...), nil
}

// emitExportAccessor builds the accessor of an exported global, table or tag
// that the entry-export list names: a function that nameExports names like an
// export wrapper and that returns the global's current value, or the table or
// the tag itself (see tableType and tagType). A linker exports a data symbol as
// a global holding its address, which is how an embedder finds the words it
// shares with the module. Without an entry-export list there are no accessors.
func (t *translator) emitExportAccessor(exp wasm.Export) (*ast.FuncDecl, error) {
	var typ, val ast.Expr
	switch {
	case exp.Kind == wasm.ExportTable:
		typ, val = tableType(t.mod.TableSpace()[exp.Index]), t.fieldRef(tableField(exp.Index))
	case exp.Kind == wasm.ExportTag:
		typ = t.tagType(t.mod.TagSpace()[exp.Index])
		val = &ast.TypeAssertExpr{X: t.tagRef(exp.Index), Type: typ}
	case exp.Index < t.mod.NumImportedGlobals:
		return nil, fmt.Errorf("wasm2go: entry export %q is an imported global, which is not supported", exp.Name)
	default:
		global := t.mod.Globals[exp.Index-t.mod.NumImportedGlobals].Type.Type
		typ, val = goTypeOf(global), t.leave(t.fieldRef(fmt.Sprintf("g%d", exp.Index)), global)
	}
	return t.moduleFunc("_", nil, []*ast.Field{{Type: typ}}, &ast.ReturnStmt{Results: []ast.Expr{val}}), nil
}

// moduleFunc returns a method of the Module, or in the output of several
// packages a function that has it as its first parameter, m in both.
func (t *translator) moduleFunc(name string, params, results []*ast.Field, body ...ast.Stmt) *ast.FuncDecl {
	fn := &ast.FuncDecl{
		Name: newID(name),
		Type: &ast.FuncType{Params: &ast.FieldList{List: params}, Results: &ast.FieldList{List: results}},
		Body: &ast.BlockStmt{List: body},
	}
	receiver := []*ast.Field{{Names: []*ast.Ident{newID("m")}, Type: t.moduleType()}}
	if t.multiPackage {
		fn.Type.Params.List = append(receiver, params...)
	} else {
		fn.Recv = &ast.FieldList{List: receiver}
	}
	return fn
}

// memoryGrowHelper names the helper memory.grow lowers to for the module's
// memory.
func (t *translator) memoryGrowHelper() string {
	if t.mod.Memory64() {
		return "memoryGrow64"
	}
	return "memoryGrow"
}

// pagesType is the Go type of a number of the memory's pages.
func (t *translator) pagesType() string {
	if t.mod.Memory64() {
		return "int64"
	}
	return "int32"
}

// memoryMax is the most bytes that the module's memory can have. The declared
// maximum may be more of them than a uint64 holds.
func (t *translator) memoryMax() uint64 {
	limit := t.linearMemoryLimit()
	if l := t.mod.MemorySpace()[0].Limits; l.HasMax {
		return min(l.Max, limit>>16) << 16
	}
	return limit
}

// helpersSrc is the embedded helpers.go source.
//
// Implemented in helpers.go (sibling file); this is just the declaration.
var helpersSrc string

// emitHelpers parses helpers.go (lazily) and pulls out only the requested
// helpers. Resolves their stdlib package usage and registers them into t.imports.
func (t *translator) emitHelpers() ([]ast.Decl, error) {
	if len(t.helpers) == 0 && !t.usesWasmExc {
		return nil, nil
	}
	if t.helpersFile == nil {
		f, err := parser.ParseFile(t.fset, "helpers.go", helpersSrc, parser.ParseComments)
		if err != nil {
			return nil, fmt.Errorf("parse embedded helpers: %w", err)
		}
		// Synthetic fused-SIMD helpers (simd_fuse.go) join the embedded
		// set here so name resolution, transitive dependency closure,
		// and the multi-package export rename all treat them like any
		// other helper. All shapes are interned by now: emitHelpers
		// runs after every function body has been emitted.
		f.Decls = append(f.Decls, t.fusedHelperDecls()...)
		t.helpersFile = f
	}
	// Build the set of helper-function names defined in helpers.go so
	// we can resolve transitive dependencies between helpers (e.g.
	// i32_div_u_s calls i32_div_u, mstore8 references store8, ...).
	helperNames := map[string]bool{}
	for _, decl := range t.helpersFile.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil {
			helperNames[fn.Name.Name] = true
		}
	}
	// Fixed-point: include every helper that any already-requested
	// helper transitively calls. Iterate until the request set stops
	// growing — typical chains are 1–2 hops, so we converge fast.
	for {
		changed := false
		for _, decl := range t.helpersFile.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil {
				continue
			}
			if !t.helpers[fn.Name.Name] {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				id, ok := call.Fun.(*ast.Ident)
				if !ok {
					return true
				}
				if !helperNames[id.Name] {
					return true
				}
				if !t.helpers[id.Name] {
					t.helpers[id.Name] = true
					changed = true
				}
				return true
			})
		}
		if !changed {
			break
		}
	}
	var out []ast.Decl
	for _, decl := range t.helpersFile.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		if !t.helpers[fn.Name.Name] {
			continue
		}
		startsThread := fn.Name.Name == "threadLaunch"
		// Resolve which stdlib packages this helper references.
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			switch id.Name {
			case "math":
				t.use("math")
			case "bits":
				t.use("math/bits")
			case "binary":
				t.use("encoding/binary")
			case "runtime":
				t.use("runtime")
			case "unsafe":
				t.use("unsafe")
			case "atomic":
				t.use("sync/atomic")
			case "time":
				t.use("time")
			case "bytes":
				t.use("bytes")
			case "sync":
				t.use("sync")
			}
			return true
		})
		// In multi-package mode helpers live in `base` and must be exported
		// to be callable from chunk packages. Rename the function, any
		// `m.memory`/`m.maxMem` field accesses, and any bare-name calls
		// to other helpers (e.g. i32_div_u_s → i32_div_u) in the body
		// to their capitalized form. The rewrite set also carries the wasmExc
		// TYPE name so the EH helpers (wasm_catch/wasm_throw) reference the
		// exported `WasmExc` in both their SIGNATURE and BODY — matching the
		// exported type decl emitted below and the base.WasmExc references the
		// chunk bodies use.
		if t.multiPackage {
			rewriteNames := make(map[string]bool, len(helperNames)+1)
			for k := range helperNames {
				rewriteNames[k] = true
			}
			rewriteNames["wasmExc"] = true
			// The threads types live in base and are exported there
			// (ThreadPool/WasiThreadStarter); helper bodies that name them
			// (threadSpawn's interface assertion, the pool methods) must
			// follow, or base won't compile.
			rewriteNames["threadPool"] = true
			rewriteNames["wasiThreadStarter"] = true
			renamed := *fn
			renamed.Name = newID(capitalize(fn.Name.Name))
			// Only rebuild the signature when it actually references a rewritten
			// name (e.g. wasm_catch returns *wasmExc). rewriteHelperNode emits
			// position-less nodes, which would displace any //go: directive
			// comment on the FuncDecl — so leave untouched signatures alone.
			if funcTypeRefsAny(fn.Type, rewriteNames) {
				renamed.Type = rewriteHelperNode(fn.Type, rewriteNames).(*ast.FuncType)
			}
			renamed.Body = rewriteHelperBody(fn.Body, rewriteNames)
			fn = &renamed
		}
		if startsThread {
			fn = t.withThreadTables(fn)
		}
		out = append(out, fn)
	}
	// spinRelax carries package-level state the function-only extraction
	// above cannot see: emit its Gosched rate-limit counter alongside it.
	// The name stays unexported even in multi-package mode — only the
	// helper itself is called cross-package, the counter is base-internal.
	if t.helpers["spinRelax"] {
		out = append(out, &ast.GenDecl{
			Tok: token.VAR,
			Specs: []ast.Spec{&ast.ValueSpec{
				Names: []*ast.Ident{newID("spinRelaxColdCalls")},
				Type:  newID("uint32"),
			}},
		})
	}
	// spinAgents is shared between threadLaunch (any memory-bearing module
	// carries the threads helpers) and spinRelax: the live spawned-agent
	// gauge the guard compares with GOMAXPROCS.
	if t.helpers["spinRelax"] || len(t.mod.MemorySpace()) > 0 {
		out = append(out, &ast.GenDecl{
			Tok: token.VAR,
			Specs: []ast.Spec{&ast.ValueSpec{
				Names: []*ast.Ident{newID("spinAgents")},
				Type:  newID("int32"),
			}},
		}, &ast.GenDecl{
			Tok: token.VAR,
			Specs: []ast.Spec{&ast.ValueSpec{
				Names: []*ast.Ident{newID("spinOversubscribed")},
				Type:  newID("uint32"),
			}},
		})
	}
	// The wasmExc type is not a FuncDecl, so pull it in explicitly whenever the
	// module throws or catches. In multi-package mode the type lives in base and
	// must be exported (WasmExc) so chunk packages can name it; single-package
	// keeps it unexported (wasmExc). Field names (Tag, Vals) are already
	// exported, so only the type name needs capitalizing.
	// Memory-bearing modules always carry the threads types: the Module struct
	// embeds threadPool (memSize/memShared/threads are declared together), and
	// threadSpawn asserts the module against wasiThreadStarter. Both are
	// zero-cost when the guest never spawns.
	if len(t.mod.MemorySpace()) > 0 {
		for _, decl := range t.helpersFile.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || (ts.Name.Name != "threadPool" && ts.Name.Name != "wasiThreadStarter") {
					continue
				}
				emitted := ts
				if t.multiPackage {
					renamed := *ts
					renamed.Name = newID(capitalize(ts.Name.Name))
					emitted = &renamed
				}
				out = append(out, &ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{emitted}})
			}
		}
		// threadPool's methods (wake) ride along with the type.
		for _, decl := range t.helpersFile.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || len(fn.Recv.List) == 0 {
				continue
			}
			star, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			id, ok := star.X.(*ast.Ident)
			if !ok || id.Name != "threadPool" {
				continue
			}
			if t.multiPackage {
				// The receiver type was exported above; the methods must
				// follow it (and their bodies may name other helpers).
				renamed := *fn
				recv := *fn.Recv.List[0]
				recv.Type = &ast.StarExpr{X: newID("ThreadPool")}
				renamed.Recv = &ast.FieldList{List: []*ast.Field{&recv}}
				renamed.Body = rewriteHelperBody(fn.Body, map[string]bool{
					"threadPool": true, "wasiThreadStarter": true,
				})
				out = append(out, &renamed)
				continue
			}
			out = append(out, fn)
		}
	}
	// The values the memory traps panic with are types with a method, which
	// the function-only extraction above cannot see. They stay unexported in
	// both layouts, so that a trap value's dynamic type is the same; base
	// exports an alias of each, MemoryOutOfBounds and UnalignedAtomic, for
	// the tests in the other packages (trapStmt).
	var trapTypes []string
	if t.helpers["wasm_trap_memory_oob"] {
		trapTypes = append(trapTypes, "memoryOutOfBounds")
	}
	if t.helpers["trapUnaligned"] {
		trapTypes = append(trapTypes, "unalignedAtomic")
	}
	for _, typ := range trapTypes {
		for _, decl := range t.helpersFile.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				if d.Tok == token.TYPE && len(d.Specs) == 1 && d.Specs[0].(*ast.TypeSpec).Name.Name == typ {
					out = append(out, d)
					if t.multiPackage {
						out = append(out, &ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{&ast.TypeSpec{
							Name: newID(capitalize(typ)), Assign: 1, Type: newID(typ),
						}}})
					}
				}
			case *ast.FuncDecl:
				if d.Recv != nil && len(d.Recv.List) == 1 {
					if id, ok := d.Recv.List[0].Type.(*ast.Ident); ok && id.Name == typ {
						out = append(out, d)
					}
				}
			}
		}
	}
	if t.usesWasmExc {
		for _, decl := range t.helpersFile.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || ts.Name.Name != "wasmExc" {
					continue
				}
				emitted := ts
				if t.multiPackage {
					renamedTS := *ts
					renamedTS.Name = newID("WasmExc")
					emitted = &renamedTS
				}
				out = append(out, &ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{emitted}})
			}
		}
	}
	// One stdlib scan over EVERYTHING emitHelpers emits — functions, type
	// decls, methods. The per-function scan above misses types: ThreadPool
	// carries atomic.Int32/sync.WaitGroup fields, and emitting it into base
	// without registering sync/atomic left the base package uncompilable
	// (the base import snapshot is taken before the Module struct's own
	// use() calls run).
	for _, decl := range out {
		ast.Inspect(decl, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			switch id.Name {
			case "math":
				t.use("math")
			case "bits":
				t.use("math/bits")
			case "binary":
				t.use("encoding/binary")
			case "runtime":
				t.use("runtime")
			case "unsafe":
				t.use("unsafe")
			case "atomic":
				t.use("sync/atomic")
			case "time":
				t.use("time")
			case "sync":
				t.use("sync")
			case "debug":
				t.use("runtime/debug")
			}
			return true
		})
	}
	return out, nil
}

// funcTypeRefsAny reports whether a helper's signature (params/results)
// references any identifier in names — used to decide whether the signature
// must be rebuilt for multi-package export (which would otherwise strip
// position info from an otherwise-unchanged signature).
func funcTypeRefsAny(ft *ast.FuncType, names map[string]bool) bool {
	found := false
	ast.Inspect(ft, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && names[id.Name] {
			found = true
			return false
		}
		return true
	})
	return found
}

// rewriteHelperBody rewrites a helper body for multi-package output, IN
// PLACE: `m.<field>` selectors get exported field names, and bare identifiers
// in the rename set (helper functions, the wasmExc/threads types) get
// capitalized. A previous version hand-walked the AST node by node and
// silently skipped every node type it didn't enumerate — helpers using
// select/go/defer (the atomics wait/park helpers) kept lowercase references
// and broke the base package. ast.Inspect visits everything.
//
// Two passes: the first records every SelectorExpr.Sel identifier so the
// second never confuses a field/method selector with a bare name — `x.wake`
// must not become `x.Wake` just because a helper is named wake.
func rewriteHelperBody(body *ast.BlockStmt, helperNames map[string]bool) *ast.BlockStmt {
	rewriteHelperInPlace(body, helperNames)
	return body
}

// rewriteHelperNode applies the same rewrite to any node (used for helper
// signatures whose types name wasmExc etc.); returns the node for
// call-site convenience.
func rewriteHelperNode(n ast.Node, helperNames map[string]bool) ast.Node {
	rewriteHelperInPlace(n, helperNames)
	return n
}

func rewriteHelperInPlace(n ast.Node, helperNames map[string]bool) {
	if n == nil {
		return
	}
	sels := map[*ast.Ident]bool{}
	ast.Inspect(n, func(c ast.Node) bool {
		if se, ok := c.(*ast.SelectorExpr); ok {
			sels[se.Sel] = true
		}
		return true
	})
	ast.Inspect(n, func(c ast.Node) bool {
		switch v := c.(type) {
		case *ast.SelectorExpr:
			if id, ok := v.X.(*ast.Ident); ok && id.Name == "m" {
				if len(v.Sel.Name) > 0 && v.Sel.Name[0] >= 'a' && v.Sel.Name[0] <= 'z' {
					v.Sel.Name = capitalize(v.Sel.Name)
				}
			}
		case *ast.Ident:
			if !sels[v] && helperNames[v.Name] {
				v.Name = capitalize(v.Name)
			}
		}
		return true
	})
}
