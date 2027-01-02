package gcasm

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/goccy/wasm2go/internal/asmhost"
	"github.com/goccy/wasm2go/internal/simdfuse"
	"github.com/goccy/wasm2go/internal/vecasm"
	"github.com/goccy/wasm2go/internal/wasm"
)

// Build orchestrates the gcasm backend over one translated module:
// filter the translated tree to its pure form, compile it with gc,
// capture the listings, transform every eligible FnN into ABI0 .s,
// and emit the amd64 bundle files. Functions whose own signature
// stack-assigns under ABIInternal (and any transform failure) fall
// back to their pure bodies on amd64 too — per-function fallback
// keeps the bundle correct for every shape.
//
// Inputs: the wasm module (exact FnN signatures), the translated main
// source + result files (as produced by codegen.Translate), and the
// OutputImportPath. Output: a file map to MERGE over the translated
// tree — it leaves the pure files under their constraint
// (asmhost.GoConstraint), drops the own-backend .s/decls files (returning empty content marks deletion:
// callers skip writing empties), and adds the assembly files (see writeAsm)
// and the decls files (see writeDecls) per package.
type BuildStats struct {
	Transformed int
	Fallback    int
	JumpTables  int
	// AsmOverrides counts functions whose feature bodies came from
	// the project's assembly-override manifest (see asmoverride.go).
	AsmOverrides int
}

// fnSym matches generated function symbols: fn0 (single-package,
// lowercase) or Fn0 (multi-package, exported for cross-chunk calls).
var fnSymRe = regexp.MustCompile(`^[Ff]n(\d+)$`)

type bundlePkg struct {
	relDir string // "" for the root package
	path   string // import path
}

// Build runs the capture+transform pipeline. mainSrc may be empty
// (multi-package mode leaves the root writer empty). The returned map
// contains ONLY files gcasm adds or replaces; a nil entry value means
// "delete this file from the tree".
// SynthSig is the wasm-typed signature of a synthetic (outlined)
// function, keyed by bare name. Bodies with a listed signature are
// transformed exactly like translated FnN bodies.
type SynthSig struct {
	Params []wasm.ValType
	Result *wasm.ValType
	// Packed: the caller passes (m, *[len(Params)]uint64) and the
	// body unpacks — the register ABI carries any boundary width.
	Packed bool
}

func Build(mod *wasm.Module, mainSrc []byte, resFiles map[string][]byte, importPath string, fused map[string]*simdfuse.Tree, outlined map[string][]string, synth map[string]SynthSig, cfg Config) (map[string][]byte, *BuildStats, error) {
	all := map[string][]byte{}
	if len(mainSrc) > 0 {
		all["gen.go"] = mainSrc
		// The only package: nothing in the output has its import path.
		importPath = "wasm2go.invalid/output"
	}
	for name, data := range resFiles {
		all[name] = data
	}
	pure := PureFilter(all)

	// Assembly overrides by function symbol: the translator names a
	// defined function fn<idx> in single-package output and Fn<idx>
	// (exported across chunks) in multi-package output.
	ovr := map[string]*AsmOverride{}
	if cfg.AsmOverrides != nil {
		for _, k := range cfg.AsmOverrides.Functions {
			ovr[fmt.Sprintf("Fn%d", k.FuncIdx)] = k
			ovr[fmt.Sprintf("fn%d", k.FuncIdx)] = k
		}
	}

	// Capture tree.
	dir, err := os.MkdirTemp("", "gcasm-capture-*")
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if rerr := os.RemoveAll(dir); rerr != nil {
			// Best-effort temp cleanup; the OS reaps the rest.
			_ = rerr
		}
	}()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module "+importPath+"\n\ngo 1.25.0\n"), 0o644); err != nil {
		return nil, nil, err
	}
	pkgSet := map[string]bundlePkg{"": {relDir: "", path: importPath}}
	for name, data := range pure {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return nil, nil, err
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			return nil, nil, err
		}
		if d := filepath.Dir(name); d != "." {
			pkgSet[d] = bundlePkg{relDir: d, path: importPath + "/" + d}
		}
	}
	// Capture each target architecture. Signatures/fallback decisions
	// are arch-independent; only the instruction bodies and data syms
	// differ, so each arch gets its own fns/datas.
	type archCapture struct {
		fns   []*Fn
		dm    map[string]*DataSym
		byPkg map[string][]*Fn
	}
	caps := map[string]*archCapture{}
	var pkgPaths []string
	for _, p := range pkgSet {
		pkgPaths = append(pkgPaths, p.path)
	}
	for _, spec := range archSpecs {
		afns, adatas, cerr := captureArch(dir, importPath+"/...", spec.name, pkgPaths...)
		if cerr != nil {
			return nil, nil, fmt.Errorf("capture %s: %w", spec.name, cerr)
		}
		adm := map[string]*DataSym{}
		for _, d := range adatas {
			adm[d.Name] = d
		}
		caps[spec.name] = &archCapture{fns: afns, dm: adm}
	}

	// Signatures. FnN come from the wasm module (exact); everything
	// else from parsing the pure sources per package.
	pkgSigs := map[string]map[string]goSigB{} // relDir → name → sig
	for name, data := range pure {
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		rel := filepath.Dir(name)
		if rel == "." {
			rel = ""
		}
		if pkgSigs[rel] == nil {
			pkgSigs[rel] = map[string]goSigB{}
		}
		if err := parseSigsAST(data, pkgSigs[rel]); err != nil {
			return nil, nil, fmt.Errorf("parse %s: %w", name, err)
		}
	}

	// The fallback set is decided by signature alone, up front, so
	// call sites can pick the right cross-package mechanism.
	fnKinds := func(idx uint32) (params []ArgKind, names []string, hasRes bool, res ArgKind) {
		ft := mod.FuncTypeOf(idx)
		params = []ArgKind{ArgPtr}
		names = []string{"m"}
		for i, p := range ft.Params {
			params = append(params, wasmKind(p))
			names = append(names, fmt.Sprintf("l%d", i))
		}
		if len(ft.Results) == 1 {
			hasRes, res = true, wasmKind(ft.Results[0])
		}
		return
	}
	// DUFFZERO/DUFFCOPY functions fall back to pure (see errUnsupportedDuff).
	// Whether gc emits a duff sequence is toolchain- AND arch-dependent, so
	// take the UNION across every captured arch — a function that duffs on
	// one arch falls back on all of them, keeping the fallback set
	// arch-consistent (the pure guard and cross-package wiring assume it).
	duffIdx := map[uint32]bool{}
	for _, spec := range archSpecs {
		for _, f := range caps[spec.name].fns {
			if !hasDuffPseudo(f.Insns) {
				continue
			}
			i := strings.LastIndex(f.Name, ".")
			if i < 0 {
				continue
			}
			m := fnSymRe.FindStringSubmatch(f.Name[i+1:])
			if m == nil {
				continue
			}
			if idx64, perr := strconv.ParseUint(m[1], 10, 32); perr == nil {
				duffIdx[uint32(idx64)] = true
			}
		}
	}
	isFallbackSig := func(idx uint32) bool {
		if duffIdx[idx] || cfg.GoBodies[idx] {
			return true
		}
		ft := mod.FuncTypeOf(idx)
		if len(ft.Results) > 1 {
			return true
		}
		// A v128 is passed and returned on the stack.
		params, _, hasRes, res := fnKinds(idx)
		if res == ArgV128 || res == ArgRef || slices.Contains(params, ArgRef) {
			return true
		}
		args, _, err := AssignABIInternal(params, hasRes, res)
		if err != nil {
			return true
		}
		for _, a := range args {
			if a.Reg == "" {
				return true
			}
		}
		return false
	}

	out := map[string][]byte{}
	stats := &BuildStats{}
	var pkgList []string
	for rel := range pkgSet {
		pkgList = append(pkgList, rel)
	}
	sort.Strings(pkgList)

	// Group each arch's captured fns by package relDir; record each
	// symbol's owning package for cross-chunk reference resolution.
	// The owner map is PER ARCH: direct cross-chunk asm CALLs (see
	// calleeSig) are sound only when the callee's own package emits
	// either the TEXT or the gcasmABI0Keep anchor for it on the SAME
	// arch, which is exactly membership in that arch's capture.
	fnOwnerByArch := map[string]map[string]string{} // arch → "Fn83" → qualified path
	for _, spec := range archSpecs {
		ac := caps[spec.name]
		ac.byPkg = map[string][]*Fn{}
		fnOwner := map[string]string{}
		fnOwnerByArch[spec.name] = fnOwner
		for _, f := range ac.fns {
			i := strings.LastIndex(f.Name, ".")
			if i < 0 {
				continue
			}
			if _, isSynth := synth[f.Name[i+1:]]; !isSynth && !fnSymRe.MatchString(f.Name[i+1:]) {
				continue
			}
			fpkg := f.Name[:i]
			rel := strings.TrimPrefix(strings.TrimPrefix(fpkg, importPath), "/")
			ac.byPkg[rel] = append(ac.byPkg[rel], f)
			fnOwner[f.Name[i+1:]] = fpkg
		}
	}

	// asmByPkg and declsByPkg hold, by package and architecture, the
	// package's assembly and what its decls files declare; the files are
	// written once every architecture is built (see writeAsm, writeDecls).
	asmByPkg := map[string]map[string]*pkgAsm{}
	declsByPkg := map[string]map[string]*pkgDecls{}
	for i, spec := range archSpecs {
		ac := caps[spec.name]
		// stats accumulate across arches; count only the first
		// so Transformed/Fallback reflect the fn set, not 2×.
		archStats := stats
		if i > 0 {
			archStats = &BuildStats{}
		}
		// The Module field offsets for the SIMD memory-op splices,
		// read from this arch's captured probe. nil (no probe in the
		// capture — a module with no SIMD) keeps memory ops on the
		// marshalled path.
		modOffs := FindModuleOffsets(ac.fns, spec.name)
		var helpers []string // those of all packages (pkgDecls.helpers)
		for _, rel := range pkgList {
			pfns := ac.byPkg[rel]
			if len(pfns) == 0 {
				continue
			}
			asm, pd, err := buildPkg(mod, importPath, rel, pfns, ac.dm, pkgSigs, fnKinds, isFallbackSig, fnOwnerByArch[spec.name], pure, archStats, spec, modOffs, fused, outlined[rel], synth, ovr, cfg)
			if err != nil {
				return nil, nil, fmt.Errorf("gcasm bundle %s/%s: %w", pkgOrRoot(rel), spec.name, err)
			}
			if asmByPkg[rel] == nil {
				asmByPkg[rel] = map[string]*pkgAsm{}
			}
			if declsByPkg[rel] == nil {
				declsByPkg[rel] = map[string]*pkgDecls{}
			}
			asmByPkg[rel][spec.name] = asm
			declsByPkg[rel][spec.name] = pd
			helpers = append(helpers, pd.helpers...)
		}
		if !asmhost.Plan9AsmPathSafe(importPath) {
			continue // the assembly calls none by its name
		}
		// The assembly of other packages can only call a Go function for
		// which the compiler makes an ABI0 wrapper. It does so for one that
		// the assembly of its own package names, or that has a linkname.
		slices.Sort(helpers)
		for _, sym := range slices.Compact(helpers) {
			i := strings.LastIndex(sym, ".")
			rel, name := strings.TrimPrefix(strings.TrimPrefix(sym[:i], importPath), "/"), sym[i+1:]
			if declsByPkg[rel] == nil {
				declsByPkg[rel] = map[string]*pkgDecls{}
			}
			pd := declsByPkg[rel][spec.name]
			if pd == nil {
				pd = &pkgDecls{constraint: asmhost.AsmConstraint(mod, spec.name), pkgName: pkgNameOf(rel, pure)}
				declsByPkg[rel][spec.name] = pd
			}
			pd.parts = append(pd.parts, declPart{key: "linkname " + name, text: "//go:linkname " + name + "\n"})
		}
	}
	for rel, byArch := range declsByPkg {
		prefix := ""
		if rel != "" {
			prefix = rel + "/"
		}
		writeAsm(out, prefix, asmByPkg[rel])
		writeDecls(out, prefix, byArch)
	}

	// Interface-method keep-alives: import calls (m.XImports.M(...))
	// live in ASSEMBLY after the transform, so the linker's method
	// pruning sees no Go-level interface call of those names and
	// fills every itab slot with runtime.unreachableMethod. Method
	// EXPRESSIONS pin the names. Emitted next to each file that
	// declares a *Imports interface.
	keepByDir := map[string][]string{}
	for name, data := range pure {
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		d := filepath.Dir(name)
		if d == "." {
			d = ""
		}
		for _, im := range ifaceRe.FindAllStringSubmatch(string(data), -1) {
			iface, err := parser.ParseExpr(im[2])
			if err != nil {
				return nil, nil, fmt.Errorf("gcasm bundle: interface %s: %w", im[1], err)
			}
			for _, method := range iface.(*ast.InterfaceType).Methods.List {
				var args []string
				for _, param := range method.Type.(*ast.FuncType).Params.List {
					// The module, a v128, or a number, to which 0 converts.
					arg := "0"
					switch kind, ok := exprKind(param.Type); {
					case ok && kind == ArgPtr:
						arg = "nil"
					case ok && kind == ArgV128:
						arg = goTypeName(kind) + "{}"
					}
					for range max(len(param.Names), 1) {
						args = append(args, arg)
					}
				}
				keepByDir[d] = append(keepByDir[d],
					fmt.Sprintf("(%s)(nil).%s(%s)", im[1], method.Names[0].Name, strings.Join(args, ", ")))
			}
		}
	}
	for d, ifaces := range keepByDir {
		sort.Strings(ifaces)
		prefix := ""
		if d != "" {
			prefix = d + "/"
		}
		// One keep-alive per gcasm arch (the itab pruning happens per
		// linked binary, i.e. per arch).
		for _, spec := range archSpecs {
			var ob strings.Builder
			ob.WriteString("//go:build " + asmhost.AsmConstraint(mod, spec.name) + "\n\n")
			ob.WriteString("// Code generated by wasm2go (gcasm backend). DO NOT EDIT.\n//\n")
			ob.WriteString("// Import calls live in assembly, invisible to the linker's\n")
			ob.WriteString("// method pruning, which would fill every itab slot with\n")
			ob.WriteString("// runtime.unreachableMethod. init() is always reachable, so\n")
			ob.WriteString("// the never-taken calls below emit genuine interface call\n")
			ob.WriteString("// sites that pin each method. gcasmKeepAlive is never set.\n\n")
			ob.WriteString("package " + pkgNameOf(d, pure) + "\n\nvar gcasmKeepAlive bool\n\nfunc init() {\n\tif !gcasmKeepAlive {\n\t\treturn\n\t}\n")
			for _, call := range ifaces {
				ob.WriteString("\t" + call + "\n")
			}
			ob.WriteString("}\n")
			out[prefix+"keepalive_"+spec.name+".go"] = []byte(ob.String())
		}
	}

	// Rewrite the translated tree around the gcasm files: the
	// own-backend asm (.s) and its decls/alias sources (built where the
	// assembly is) go away, and the pure files stay under their
	// constraint, for every other host.
	for name, data := range all {
		if base := filepath.Base(name); strings.HasPrefix(base, "simd_") || strings.HasPrefix(base, "cpufeat_") {
			// The SIMD helper set (scalar reference + its own per-arch
			// asm + fallback aliases) and the CPU feature detection are
			// arch-complete on their own and independent of the gcasm
			// bundle — leave them untouched. In particular the
			// feature-dispatch stubs read base.HasAVX2/CPUDotProd, so
			// deleting cpufeat_amd64.go with the own-backend amd64
			// decls would break the bundle build.
			continue
		}
		switch {
		case strings.HasSuffix(name, ".s"), strings.HasSuffix(name, ".h"):
			out[name] = nil // delete
		case strings.HasPrefix(string(data), "//go:build "):
			line := string(data)
			if idx := strings.Index(line, "\n"); idx >= 0 {
				line = line[:idx]
			}
			expr := strings.TrimSpace(strings.TrimPrefix(line, "//go:build"))
			switch {
			case strings.Contains(expr, "!amd64"):
				// Keep the pure body as it is.
			case strings.Contains(expr, "amd64"):
				out[name] = nil // delete the own-backend decls/alias
			}
		}
	}
	return out, stats, nil
}

func pkgOrRoot(rel string) string {
	if rel == "" {
		return "(root)"
	}
	return rel
}

// goTypeOf returns the Go type that values of type v have in the output.
func goTypeOf(v wasm.ValType) string { return goTypeName(wasmKind(v)) }

// wasmKind returns the kind of an argument of type v.
func wasmKind(v wasm.ValType) ArgKind {
	switch v {
	case wasm.ValI32:
		return ArgI32
	case wasm.ValI64:
		return ArgI64
	case wasm.ValF32:
		return ArgF32
	case wasm.ValF64:
		return ArgF64
	case wasm.ValV128:
		return ArgV128
	}
	return ArgRef
}

// abi0ArgBytes is the ABI0 stack-argument byte count of a wasm
// signature carried behind the module pointer: m at +0, then each
// parameter at its natural size and alignment (4 for i32/f32, 8 for
// i64/f64 and each half of a v128 or of a reference), then — when there is
// a result — the result section at the next pointer-aligned offset. This is
// the "-N" the TEXT directive of the fn's own asm body carries, which the gc
// toolchain checks against the Go declaration.
func abi0ArgBytes(ft wasm.FuncType) int {
	off := 8
	add := func(v wasm.ValType) {
		sz := 8
		if v == wasm.ValI32 || v == wasm.ValF32 {
			sz = 4
		}
		off = (off + sz - 1) &^ (sz - 1)
		off += sz
		if v == wasm.ValV128 || v.IsRef() {
			off += sz
		}
	}
	for _, p := range ft.Params {
		add(p)
	}
	if len(ft.Results) > 0 {
		off = (off + 7) &^ 7
		for _, r := range ft.Results {
			add(r)
		}
	}
	return off
}

// goSigB is the bundle-side signature entry (AST-parsed).
type goSigB struct {
	params []ArgKind
	hasRes bool
	res    ArgKind
	ok     bool
	// results are the results of a function that has several (ok is then
	// false): a pair-form SIMD helper returns a v128 as two uint64.
	results []ArgKind
}

// resultKinds returns the function's results, however many they are.
func (s goSigB) resultKinds() []ArgKind {
	if s.hasRes && s.results == nil {
		return []ArgKind{s.res}
	}
	return s.results
}

// parseSigsAST extracts plain top-level function signatures via
// go/parser (exact, unlike regex parsing).
func parseSigsAST(src []byte, out map[string]goSigB) error {
	fset := token.NewFileSet()
	// SkipObjectResolution: only top-level func signatures are read
	// below (no ident.Obj / scope use), so the deprecated resolver is
	// dead work — and its maxScopeDepth=1000 bailout would reject the
	// deeply nested bodies gc compiles fine (setjmp/longjmp dispatch).
	f, err := parser.ParseFile(fset, "src.go", src, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Recv != nil {
			continue
		}
		sig := goSigB{ok: true}
		for _, fld := range fd.Type.Params.List {
			k, ok := exprKind(fld.Type)
			if !ok {
				sig.ok = false
				break
			}
			n := len(fld.Names)
			if n == 0 {
				n = 1
			}
			for i := 0; i < n; i++ {
				sig.params = append(sig.params, k)
			}
		}
		if sig.ok && fd.Type.Results != nil {
			var results []ArgKind
			for _, fld := range fd.Type.Results.List {
				k, ok := exprKind(fld.Type)
				if !ok {
					sig.ok = false
					break
				}
				for range max(len(fld.Names), 1) {
					results = append(results, k)
				}
			}
			switch {
			case !sig.ok:
			case len(results) == 1:
				sig.hasRes, sig.res = true, results[0]
			case len(results) > 1:
				sig.ok, sig.results = false, results
			}
		}
		out[fd.Name.Name] = sig
	}
	return nil
}

func exprKind(e ast.Expr) (ArgKind, bool) {
	switch t := e.(type) {
	case *ast.ArrayType:
		// [2]uint64 — a wasm v128 value (the SIMD helpers' currency).
		if l, ok := t.Len.(*ast.BasicLit); ok && l.Value == "2" {
			if id, ok := t.Elt.(*ast.Ident); ok && id.Name == "uint64" {
				return ArgV128, true
			}
		}
	case *ast.StarExpr:
		return ArgPtr, true
	case *ast.SelectorExpr:
		if id, ok := t.X.(*ast.Ident); ok && id.Name == "unsafe" && t.Sel.Name == "Pointer" {
			return ArgPtr, true
		}
	case *ast.Ident:
		switch t.Name {
		case "int32":
			return ArgI32, true
		case "uint32":
			return ArgU32, true
		case "int64", "uint64", "int", "uint":
			return ArgI64, true
		case "float32":
			return ArgF32, true
		case "float64":
			return ArgF64, true
		case "uintptr":
			return ArgPtr, true
		}
	}
	return 0, false
}

// fnBodyRe extracts one top-level function (gofmt-formatted output:
// the body's closing brace sits in column 0).
func fnBodyRe(name string) (*regexp.Regexp, error) {
	return regexp.Compile(`(?ms)^func ` + regexp.QuoteMeta(name) + `\(.*?^\}$`)
}

// stdlibWrapperTable: stdlib callees reachable from inlined helper
// bodies. Wrapper functions are emitted into the decls file; asm
// references only materialise ABI0 wrappers for same-package symbols.
var stdlibWrapperTable = map[string]struct {
	sig  goSigB
	wrap string
	body string
}{
	"math.Ceil":                 {goSigB{[]ArgKind{ArgF64}, true, ArgF64, true, nil}, "gcasmMathCeil", "func gcasmMathCeil(x float64) float64 { return math.Ceil(x) }"},
	"math.Floor":                {goSigB{[]ArgKind{ArgF64}, true, ArgF64, true, nil}, "gcasmMathFloor", "func gcasmMathFloor(x float64) float64 { return math.Floor(x) }"},
	"math.Trunc":                {goSigB{[]ArgKind{ArgF64}, true, ArgF64, true, nil}, "gcasmMathTrunc", "func gcasmMathTrunc(x float64) float64 { return math.Trunc(x) }"},
	"math.RoundToEven":          {goSigB{[]ArgKind{ArgF64}, true, ArgF64, true, nil}, "gcasmMathRoundToEven", "func gcasmMathRoundToEven(x float64) float64 { return math.RoundToEven(x) }"},
	"math.Sqrt":                 {goSigB{[]ArgKind{ArgF64}, true, ArgF64, true, nil}, "gcasmMathSqrt", "func gcasmMathSqrt(x float64) float64 { return math.Sqrt(x) }"},
	"math/bits.OnesCount32":     {goSigB{[]ArgKind{ArgU32}, true, ArgI64, true, nil}, "gcasmBitsOnesCount32", "func gcasmBitsOnesCount32(x uint32) int { return bits.OnesCount32(x) }"},
	"math/bits.OnesCount64":     {goSigB{[]ArgKind{ArgI64}, true, ArgI64, true, nil}, "gcasmBitsOnesCount64", "func gcasmBitsOnesCount64(x uint64) int { return bits.OnesCount64(x) }"},
	"math/bits.LeadingZeros32":  {goSigB{[]ArgKind{ArgU32}, true, ArgI64, true, nil}, "gcasmBitsLeadingZeros32", "func gcasmBitsLeadingZeros32(x uint32) int { return bits.LeadingZeros32(x) }"},
	"math/bits.LeadingZeros64":  {goSigB{[]ArgKind{ArgI64}, true, ArgI64, true, nil}, "gcasmBitsLeadingZeros64", "func gcasmBitsLeadingZeros64(x uint64) int { return bits.LeadingZeros64(x) }"},
	"math/bits.TrailingZeros32": {goSigB{[]ArgKind{ArgU32}, true, ArgI64, true, nil}, "gcasmBitsTrailingZeros32", "func gcasmBitsTrailingZeros32(x uint32) int { return bits.TrailingZeros32(x) }"},
	"math/bits.TrailingZeros64": {goSigB{[]ArgKind{ArgI64}, true, ArgI64, true, nil}, "gcasmBitsTrailingZeros64", "func gcasmBitsTrailingZeros64(x uint64) int { return bits.TrailingZeros64(x) }"},
}

// archSpec carries the per-architecture transform and its emission
// details so buildPkg can produce amd64 and arm64 bundles from one
// code path.
type archSpec struct {
	name      string // "amd64" / "arm64"
	transform func(*Fn, TransformOptions) (string, error)
	jtMarker  string // jump-tree marker for the stats counter
	// Feature-gated ISA dispatch: a transformed body containing
	// gatedMarker used instructions of featureVar's level. Build then
	// emits the function once per level — a <sym><gatedSuffix> feature
	// body and a <sym><portableSuffix> twin (transformed with
	// PortableSIMD) — plus a NOSPLIT tail-jump stub under the original
	// name that branches on package-local mirrors of the feature vars
	// (bools in the base package; see dispatchStub).
	gatedMarker    string
	gatedSuffix    string
	portableSuffix string
	featureVar     string
	// simdVar names the feature var of the level every body with SIMD
	// splices needs, where that is above what the architecture has as
	// such: a body with splices then is one more level, under
	// <sym><portableSuffix>, and the last one, <sym>noavx, calls the SIMD
	// helpers' Go bodies instead (TransformOptions.SimdCall).
	simdVar string
}

var allArchSpecs = []archSpec{
	// The amd64 assembly serves every GOAMD64. The splices use SSE4.1
	// (PINSRQ/PEXTRQ/PMOVSX...) and VEX encodings, so a body that holds
	// any runs only where the CPU has AVX, which v1 and v2 do not
	// promise; every CPU with AVX has v2's features.
	{name: "amd64", transform: Transform, jtMarker: "_jt",
		gatedMarker: "// avx2 dot", gatedSuffix: "avx2", portableSuffix: "avx",
		featureVar: "HasAVX2", simdVar: "HasAVX"},
	{name: "arm64", transform: TransformARM64, jtMarker: "_jt",
		gatedMarker: "// sdot v", gatedSuffix: "dotprod", portableSuffix: "generic",
		featureVar: "CPUDotProd"},
}

// archSpecs are the architectures that Build writes the assembly of.
var archSpecs = allArchSpecs

// SetArchs makes Build write the assembly of these architectures alone, until
// the returned function is called. It is for tests that run what they
// translate on the host: each architecture costs a compilation of its own.
func SetArchs(archs ...string) (restore func()) {
	prev := archSpecs
	archSpecs = slices.DeleteFunc(slices.Clone(allArchSpecs), func(spec archSpec) bool { return !slices.Contains(archs, spec.name) })
	return func() { archSpecs = prev }
}

var (
	// textArgBytesRe captures the argument area size of a body's TEXT line.
	textArgBytesRe = regexp.MustCompile(`(?m)^TEXT [^,]+, (?:[^$,]+, )?\$-?\d+-(\d+)`)
	// ifaceRe captures the name and the type of an interface for the imports
	// of a module.
	ifaceRe = regexp.MustCompile(`(?ms)^type (\S+Imports) (interface \{\n.*?^\})`)
	// fnTokRe matches the name of a function.
	fnTokRe = regexp.MustCompile(`\b[Ff]n\d+\b`)
)

// declSig renders the Go declaration signature shared by the plain
// decl and the gated stub decls. Packed boundaries carry only the
// module pointer; their values ride the per-module scratch.
func declSig(rel, name string, declParams, declResults []wasm.ValType, synth map[string]SynthSig) string {
	var sigB strings.Builder
	fmt.Fprintf(&sigB, "(m %s", moduleTypeName(rel))
	if ss, isSynth := synth[name]; !isSynth || !ss.Packed {
		for i, p := range declParams {
			fmt.Fprintf(&sigB, ", l%d %s", i, goTypeName(wasmKind(p)))
		}
	}
	sigB.WriteString(")")
	for i, r := range declResults {
		fmt.Fprintf(&sigB, "%s%d %s", []string{" (r", ", r"}[min(i, 1)], i, goTypeName(wasmKind(r)))
	}
	if len(declResults) > 0 {
		sigB.WriteString(")")
	}
	return sigB.String()
}

// buildPkg transforms one package's functions for one architecture: it
// returns the package's assembly and what its decls files declare (see
// writeAsm and writeDecls).
func buildPkg(
	mod *wasm.Module,
	importPath, rel string,
	pfns []*Fn,
	dm map[string]*DataSym,
	pkgSigs map[string]map[string]goSigB,
	fnKinds func(uint32) ([]ArgKind, []string, bool, ArgKind),
	isFallbackSig func(uint32) bool,
	fnOwner map[string]string,
	pure map[string][]byte,
	stats *BuildStats,
	arch archSpec,
	modOffs *ModuleOffsets,
	fused map[string]*simdfuse.Tree,
	outlinedNames []string,
	synth map[string]SynthSig,
	ovr map[string]*AsmOverride,
	cfg Config,
) (*pkgAsm, *pkgDecls, error) {
	selfPath := importPath
	if rel != "" {
		selfPath = importPath + "/" + rel
	}

	// Cross-package resolution state (all deterministic: sorted at
	// emission).
	goForwards := map[string]string{} // localWrap → remote qualified
	goForwardSig := map[string]goSigB{}
	stdlibUsed := map[string]bool{}

	// goBodies has the names under which the package declares the Go bodies of
	// functions, by those of the functions: the same name, or another one if only
	// some CPUs run it.
	goBodies := map[string]string{}
	// spelledRemote / pulledRemote record, per qualified symbol, every
	// remote fn this package's ASM references by its spelled dotted
	// name and every remote symbol this package's GO declares through
	// a bodyless //go:linkname pull. The two sets must stay disjoint:
	// a bodyless linkname pull of a symbol the same package's asm also
	// references makes the compiler emit a DUPOK ABI0 wrapper under the
	// REMOTE name (symabis reports the asm reference, the pull supplies
	// the declaration), and the linker keeps whichever of that wrapper
	// and the remote's real TEXT it loads first — when the wrapper wins,
	// the two ABI wrappers call each other forever and the link fails
	// with "nosplit stack over ... infinite cycle". buildPkg refuses to
	// emit such a package (see the check after the decls are built).
	spelledRemote := map[string]bool{}
	pulledRemote := map[string]bool{}
	// textNames records every captured fn that emitted a TEXT body
	// (transformed or gated-split). Together with goBodies it must
	// cover the whole capture — the invariant the post-loop check below
	// enforces.
	textNames := map[string]bool{}
	pool := &ConstPool{}
	types := &TypeTable{}
	jt := &JTTable{}
	// asmB holds the file's text after its header, which is written
	// last: the header defines the macros the text uses (see asmMacros).
	var asmB strings.Builder
	// The macros of this file. A package holding a body its module's
	// project supplies (an assembly override) has none: such a body may
	// use any name, which a macro defined above it would replace.
	macros := asmMacros{}
	// overrideOf returns the assembly override of the function name
	// for this architecture, or nil.
	overrideOf := func(name string) *AsmOverride {
		if ov := ovr[name]; ov != nil && modOffs != nil && len(ov.Bodies[arch.name]) > 0 {
			return ov
		}
		return nil
	}
	// callRefs counts, per callee, the CALLs of this package's captured
	// listings, which become the CALLs of its asm: what decides whether
	// naming a callee by a macro shortens the file (macroPays). A body
	// emitted twice (a feature-gated twin) or not at all (a fallback)
	// makes the count differ from the file's; the file then is a few
	// bytes longer than it could be, and assembles the same.
	callRefs := map[string]int{}
	for _, f := range pfns {
		if overrideOf(f.Name[strings.LastIndex(f.Name, ".")+1:]) != nil {
			macros = nil
		}
		for _, in := range f.Insns {
			if m := callRe.FindStringSubmatch(in.Text); m != nil {
				callRefs[m[1]]++
			}
		}
	}
	// decls are the declarations of the package's decls file, in order.
	var decls []declPart
	declFunc := func(name, sig string) {
		decls = append(decls, declPart{key: name, text: "func " + name + sig + "\n"})
	}
	declMirror := func(mirror, ref string) {
		decls = append(decls, declPart{key: mirror, text: fmt.Sprintf("// %s mirrors %s for the feature-dispatch stubs\n// (asm reads package-local data only).\nvar %s = %s\n\n", mirror, ref, mirror, ref)})
	}
	mirrorVars := map[string]bool{}  // feature mirrors already declared in this package
	fieldConsts := map[string]bool{} // and the offsets of fields of the Module

	// helperOperand returns how the asm names sym, a Go helper of another
	// package: by its own name, for which Build gives it a linkname in its
	// package, or, where plan 9 cannot spell the package's path, by a local Go
	// wrapper that pulls it through a linkname. The helpers are numbered in
	// the order of their first use, for the macro Hp<n> that stands for the
	// name where that pays (see asmMacros), and for the wrapper gcasmH<n>.
	helperNums := map[string]string{}
	helperOperand := func(sym string, sig goSigB) string {
		n, ok := helperNums[sym]
		if !ok {
			n = strconv.Itoa(len(helperNums))
			helperNums[sym] = n
		}
		i := strings.LastIndex(sym, ".")
		name := asmSpellPath(sym[:i]) + "·" + sym[i+1:]
		if asmhost.Plan9AsmPathSafe(sym[:i]) {
			spelledRemote[sym] = true
		} else {
			name = "·gcasmH" + n
			goForwards["gcasmH"+n] = sym
			goForwardSig["gcasmH"+n] = sig
		}
		if macroPays(callRefs[sym], "Hp"+n, name) {
			name = macros.name("Hp"+n, name)
		}
		return name
	}
	// remoteName returns how the asm names function name, of index idx,
	// of the package at path pkg (one plan 9 can spell), when the file
	// references it refs times: by the macro Fn<idx> where that pays, or
	// spelled out. Two packages never both define a function of one
	// index, so the macro stands for one symbol.
	remoteName := func(pkg, name, idx string, refs int) string {
		sym := asmSpellPath(pkg) + "·" + name
		if !macroPays(refs, "Fn"+idx, sym) {
			return sym
		}
		return macros.name("Fn"+idx, sym)
	}
	// fnOperand returns how the asm names the function name, of index idx, of the
	// module, which is in the package at path cpkg, or that of its symbols which has
	// the suffix.
	fnOperand := func(cpkg, cname string, idx uint32, suffix string) string {
		if cpkg == selfPath {
			return "·" + cname + suffix
		}
		// Remote fn (transformed or fallback): CALL the remote
		// symbol directly. The plan 9 lexer maps U+00B7 to "." and
		// U+2215 to "/", so a dotted import path is spellable in an
		// asm operand and the linker sees the canonical symbol —
		// no forwarding frame. Transformed remotes resolve against
		// the remote TEXT (ABI0, the exact layout the marshalling
		// below stages); fallback remotes resolve against the ABI0
		// wrapper their own package's gcasmABI0Keep anchor forces
		// the compiler to emit. Imports still cannot be used (chunk
		// call graphs are cyclic), but no import is needed: every
		// chunk is linked via the root package's import chain, the
		// same guarantee the old //go:linkname forwards relied on.
		// A path plan 9 cannot spell (e.g. a hyphenated host repo)
		// or a callee outside the capture keeps the historical
		// Go-wrapper hop.
		sym := cpkg + "." + cname
		if fnOwner[cname] == cpkg && asmhost.Plan9AsmPathSafe(cpkg) {
			spelledRemote[sym+suffix] = true
			return remoteName(cpkg, cname+suffix, strconv.FormatUint(uint64(idx), 10)+suffix, callRefs[sym])
		}
		wrap := "gcasmFwd" + cname
		params, _, hasRes, res := fnKinds(idx)
		sig := goSigB{params: params, hasRes: hasRes, res: res, ok: true}
		if !hasRes {
			for _, r := range mod.FuncTypeOf(idx).Results {
				sig.results = append(sig.results, wasmKind(r))
			}
		}
		goForwards[wrap] = sym
		goForwardSig[wrap] = sig
		return "·" + wrap
	}
	calleeSig := func(sym string) ([]ArgKind, bool, ArgKind, string, bool) {
		if std, ok := stdlibWrapperTable[sym]; ok {
			stdlibUsed[sym] = true
			return std.sig.params, std.sig.hasRes, std.sig.res, "·" + std.wrap, true
		}
		i := strings.LastIndex(sym, ".")
		if i < 0 || !strings.HasPrefix(sym, importPath) {
			return nil, false, 0, "", false
		}
		cpkg, cname := sym[:i], sym[i+1:]
		crel := strings.TrimPrefix(strings.TrimPrefix(cpkg, importPath), "/")
		if m := fnSymRe.FindStringSubmatch(cname); m != nil {
			idx, err := strconv.ParseUint(m[1], 10, 32)
			if err != nil {
				return nil, false, 0, "", false
			}
			params, _, hasRes, res := fnKinds(uint32(idx))
			if len(mod.FuncTypeOf(uint32(idx)).Results) > 1 || res == ArgRef || slices.Contains(params, ArgRef) {
				return nil, false, 0, "", false // cfg.GoBodies has its callers
			}
			return params, hasRes, res, fnOperand(cpkg, cname, uint32(idx), ""), true
		}
		// Helper (plain Go function) of this package or of another (base).
		hs, found := pkgSigs[crel][cname]
		if !found || !hs.ok {
			return nil, false, 0, "", false
		}
		if cpkg == selfPath {
			return hs.params, hs.hasRes, hs.res, "·" + cname, true
		}
		return hs.params, hs.hasRes, hs.res, helperOperand(sym, hs), true
	}
	// helperSig resolves the helper sym, which may have several results, for
	// a body that calls it: the assembly of cfg.VectorAsm, and one that
	// calls the pair-form SIMD helpers (TransformOptions.SimdCall).
	helperSig := func(sym string) (params, results []ArgKind, localSym string, ok bool) {
		i := strings.LastIndex(sym, ".")
		if i < 0 || !strings.HasPrefix(sym, importPath) {
			return nil, nil, "", false
		}
		cpkg, cname := sym[:i], sym[i+1:]
		hs, found := pkgSigs[strings.TrimPrefix(strings.TrimPrefix(cpkg, importPath), "/")][cname]
		if !found || !hs.ok && hs.results == nil {
			return nil, nil, "", false
		}
		if cpkg == selfPath {
			return hs.params, hs.resultKinds(), "·" + cname, true
		}
		return hs.params, hs.resultKinds(), helperOperand(sym, hs), true
	}

	// alwaysOwn reports whether f, one of cfg.VectorAsm, is also used if a CPU
	// without the feature runs the Go body. Then Go calls both the stub and that body
	// through a wrapper of the compiler, so there are two of them that do not test
	// the stack.
	alwaysOwn := func(f *vecasm.Func) bool {
		return arch.simdVar == "" || f.ArgBytes() <= vecasm.MaxArgs/2
	}
	// inRegisters has the functions that one of cfg.VectorAsm calls, and so gives the
	// arguments in registers, too, if it is one itself.
	inRegisters := map[uint32]bool{}
	for _, f := range cfg.VectorAsm[arch.name] {
		for _, idx := range f.Calls() {
			inRegisters[idx] = true
		}
	}

	sort.Slice(pfns, func(i, j int) bool { return pfns[i].Name < pfns[j].Name })
	seenSynth := map[string]bool{}
	// levelBody is a body named sym for a CPU that has featureVar.
	type levelBody struct{ featureVar, sym, text string }
	for _, f := range pfns {
		name := f.Name[strings.LastIndex(f.Name, ".")+1:]
		var params []ArgKind
		var names []string
		var hasRes bool
		var res ArgKind
		var declParams, declResults []wasm.ValType
		var argBytes string
		var goBodyOnly bool   // whether the assembly cannot come from the Go body
		var own *vecasm.Func  // that of cfg.VectorAsm
		var vector *levelBody // its text
		var entry string      // what a stub does first
		ov := overrideOf(name)
		// useGoBody leaves the function to its Go body, which also takes the
		// place of an assembly override: a body without a lowered one has
		// nothing to run on a CPU it does not cover. A failed attempt
		// may already have registered jump-table sites under syms; their
		// stubs will not exist in the emitted asm, so the registrations
		// must go with it.
		useGoBody := func(syms ...string) {
			for _, sym := range syms {
				jt.Drop(sym)
			}
			goBodies[name] = name
			stats.Fallback++
			if ov != nil {
				fmt.Fprintf(os.Stderr, "wasm2go: assembly override %s (%s) is not used: the function has no lowered assembly body to go with it\n", ov.Export, arch.name)
			}
		}
		if ss, isSynth := synth[name]; isSynth {
			seenSynth[name] = true
			if ss.Packed {
				// The boundary rides the per-module scratch; only m
				// crosses the call.
				params, names = []ArgKind{ArgPtr}, []string{"m"}
			} else {
				params, names = []ArgKind{ArgPtr}, []string{"m"}
				for i, p := range ss.Params {
					params = append(params, wasmKind(p))
					names = append(names, fmt.Sprintf("l%d", i))
				}
			}
			if ss.Result != nil {
				hasRes, res = true, wasmKind(*ss.Result)
				declResults = []wasm.ValType{*ss.Result}
			}
			declParams = ss.Params
			// Pure-Go bodies are forbidden on the asm GOARCHs, so a
			// boundary the register marshalling cannot carry is a hard
			// error — the outline eligibility caps should have kept
			// this shape from ever being extracted.
			args, _, err := AssignABIInternal(params, hasRes, res)
			if err != nil {
				return nil, nil, fmt.Errorf("outlined %s: %w", name, err)
			}
			for _, a := range args {
				if a.Reg == "" {
					return nil, nil, fmt.Errorf("outlined %s: argument beyond the register ABI", name)
				}
			}
		} else {
			m := fnSymRe.FindStringSubmatch(name)
			idx64, err := strconv.ParseUint(m[1], 10, 32)
			if err != nil {
				return nil, nil, err
			}
			idx := uint32(idx64)
			params, names, hasRes, res = fnKinds(idx)
			declParams, declResults = mod.FuncTypeOf(idx).Params, mod.FuncTypeOf(idx).Results
			goBodyOnly = isFallbackSig(idx)
			if own = cfg.VectorAsm[arch.name][idx]; own != nil && ov == nil {
				vector = &levelBody{featureVar: arch.simdVar, sym: name}
				if arch.simdVar != "" || inRegisters[idx] {
					vector.sym += arch.portableSuffix
				}
				if inRegisters[idx] {
					entry = own.FromStack()
				}
				argBytes = strconv.Itoa(own.ArgBytes())
				var fields []string
				vector.text, fields, err = own.Text(vector.sym, inRegisters[idx], func(c vecasm.Callee) (operand string, registers bool, err error) {
					if !c.Helper {
						cpkg, callee := fnOwner[c.Name], cfg.VectorAsm[arch.name][c.Index]
						if callee != nil && overrideOf(c.Name) == nil && alwaysOwn(callee) && (cpkg == selfPath || asmhost.Plan9AsmPathSafe(cpkg)) {
							return fnOperand(cpkg, c.Name, c.Index, arch.portableSuffix), true, nil
						}
						return fnOperand(cpkg, c.Name, c.Index, ""), false, nil
					}
					owner := importPath
					if rel != "" {
						owner += "/base"
					}
					_, _, operand, ok := helperSig(owner + "." + c.Name)
					if !ok {
						return "", false, fmt.Errorf("%s: no way to call %s", name, c.Name)
					}
					return operand, false, nil
				}, func(data []byte) string { return "·" + pool.addBlob(data) + "(SB)" })
				if err != nil {
					return nil, nil, err
				}
				for _, field := range fields {
					key := vecasm.FieldConst(field)
					if !fieldConsts[key] {
						fieldConsts[key] = true
						decls = append(decls, declPart{key: key, text: fmt.Sprintf("const %s = unsafe.Offsetof((%s)(nil).%s)\n", key, moduleTypeName(rel), field)})
					}
				}
			} else if goBodyOnly {
				useGoBody()
				continue
			}
		}
		// transformAs transforms the listing into a body named sym: with
		// the splices of the architecture's highest level, of the level
		// PortableSIMD allows, or with none (calls).
		transformAs := func(sym string, portable, calls bool) (string, SpliceStats, error) {
			var st SpliceStats
			opts := TransformOptions{
				SymName:      sym,
				CalleeSig:    calleeSig,
				Params:       params,
				HasResult:    hasRes,
				Result:       res,
				ArgNames:     names,
				Datas:        dm,
				Consts:       pool,
				Types:        types,
				JT:           jt,
				Macros:       macros,
				SpliceStats:  &st,
				ModOffsets:   modOffs,
				FusedSimd:    fused,
				PortableSIMD: portable,
			}
			if calls {
				opts.SimdCall = helperSig
			}
			text, err := arch.transform(f, opts)
			return text, st, err
		}
		// fallsBack reports whether err, from transforming this function,
		// leaves it to its Go body: a duff body, a jump table that the
		// leaf asm cannot reproduce, or a SIMD call past
		// what a splice can hold (transparent to callers), rather than
		// aborting the whole bundle. Outlined bodies are the exception:
		// they must not exist as pure Go on the asm GOARCHs, so nothing
		// may quietly degrade.
		fallsBack := func(err error) bool {
			_, isSynth := synth[name]
			return !isSynth && (errors.Is(err, errUnsupportedDuff) || errors.Is(err, errUnsupportedJumpTable) || errors.Is(err, errSimdPairUnspliced))
		}
		// emit writes the function: a body of its name alone, or a dispatch stub and
		// one body per CPU level, most specific first, of which the last one tests
		// nothing.
		emit := func(levels ...levelBody) {
			if slices.ContainsFunc(levels, func(l levelBody) bool { return strings.Contains(l.text, arch.jtMarker) }) {
				stats.JumpTables++
			}
			stats.Transformed++
			textNames[name] = true
			sig := declSig(rel, name, declParams, declResults, synth)
			if last := len(levels) - 1; levels[last].sym != name {
				var tested [][2]string
				for _, l := range levels[:last] {
					mirror := "gcasm" + l.featureVar
					if !mirrorVars[mirror] {
						mirrorVars[mirror] = true
						ref := l.featureVar
						if rel != "" && rel != "base" {
							ref = "base." + ref
						}
						declMirror(mirror, ref)
					}
					tested = append(tested, [2]string{mirror, l.sym})
				}
				asmB.WriteString(dispatchStub(arch.name, name, entry, tested, levels[last].sym, argBytes) + "\n")
			}
			for _, l := range levels {
				if l.text == "" {
					continue // goBodies has it
				}
				asmB.WriteString(l.text + "\n")
				if l.sym != name {
					declFunc(l.sym, sig)
				}
			}
			declFunc(name, sig)
		}
		if vector != nil && vector.featureVar == "" {
			emit(*vector)
			continue
		}
		if vector != nil {
			// What a CPU without the feature runs is made from the Go body, or is it.
			sym := name + "noavx"
			text, err := "", error(nil)
			if !goBodyOnly {
				text, _, err = transformAs(sym, true, true)
			}
			if fallsBack(err) {
				jt.Drop(sym)
			} else if err != nil {
				return nil, nil, fmt.Errorf("transform %s (twin that calls the SIMD helpers): %w", f.Name, err)
			}
			if text == "" {
				if !alwaysOwn(own) {
					useGoBody()
					continue
				}
				goBodies[name] = sym
			}
			emit(*vector, levelBody{"", sym, text})
			continue
		}
		body, st, err := transformAs(name, false, false)
		if fallsBack(err) {
			useGoBody(name)
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("transform %s: %w", f.Name, err)
		}
		// An assembly override rides the same split as a feature-gated
		// body: its bodies become the feature-selected symbols, and the
		// lowered body, transformed with PortableSIMD, stays as the twin.
		if ov != nil && strings.Contains(body, arch.jtMarker) {
			return nil, nil, fmt.Errorf("transform %s: assembly override %s: the lowered body carries a jump table, which the override split does not support", f.Name, ov.Export)
		}
		gated := strings.Contains(body, arch.gatedMarker)
		if ov == nil && !gated && (st.Spliced == 0 || arch.simdVar == "") {
			emit(levelBody{"", name, body})
			continue
		}

		// The function has one body per CPU level. Each body registers its jump
		// tables under its own symbol.
		jt.Drop(name)
		m := textArgBytesRe.FindStringSubmatch(body)
		if m == nil {
			return nil, nil, fmt.Errorf("transform %s: no arg size in the TEXT header", f.Name)
		}
		argBytes = m[1]
		var levels []levelBody
		switch {
		case ov != nil:
			if want := abi0ArgBytes(mod.FuncTypeOf(ov.FuncIdx)); argBytes != strconv.Itoa(want) {
				return nil, nil, fmt.Errorf("transform %s: assembly override %s: the lowered body declares a %s-byte argument frame, the ABI rule gives %d", f.Name, ov.Export, argBytes, want)
			}
			trapSym := "·wasm_trap_simd_oob"
			if rel != "" && rel != "base" {
				hs, found := pkgSigs["base"]["Wasm_trap_simd_oob"]
				if !found || !hs.ok {
					return nil, nil, fmt.Errorf("transform %s: assembly override %s: no signature for base.Wasm_trap_simd_oob", f.Name, ov.Export)
				}
				trapSym = helperOperand(importPath+"/base.Wasm_trap_simd_oob", hs)
			}
			for _, ob := range ov.Bodies[arch.name] {
				featureVar := ""
				for _, l := range overrideFeatureLevels[arch.name] {
					if l.name == ob.Feature {
						featureVar = l.featureVar
					}
				}
				bsym := name + "ovr" + ob.Feature
				levels = append(levels, levelBody{featureVar, bsym, asmOverrideText(arch.name, bsym, trapSym, modOffs, ob, argBytes)})
			}
		case gated:
			sym := name + arch.gatedSuffix
			text, _, err := transformAs(sym, false, false)
			if err != nil {
				// The same transform succeeded under the function's name.
				return nil, nil, fmt.Errorf("transform %s (%s): %w", f.Name, sym, err)
			}
			levels = append(levels, levelBody{arch.featureVar, sym, text})
		}
		// An override of the splices' own level replaces the lowered body.
		if len(levels) == 0 || levels[len(levels)-1].featureVar != arch.simdVar {
			sym := name + arch.portableSuffix
			text, st, err := transformAs(sym, ov != nil || gated, false)
			if fallsBack(err) {
				useGoBody(name+arch.gatedSuffix, sym)
				continue
			}
			if err != nil {
				return nil, nil, fmt.Errorf("transform %s (portable twin): %w", f.Name, err)
			}
			if strings.Contains(text, arch.gatedMarker) {
				return nil, nil, fmt.Errorf("transform %s: portable twin still contains gated instructions", f.Name)
			}
			featureVar := ""
			if st.Spliced > 0 {
				featureVar = arch.simdVar
			}
			levels = append(levels, levelBody{featureVar, sym, text})
		}
		if levels[len(levels)-1].featureVar != "" {
			sym := name + "noavx"
			text, _, err := transformAs(sym, true, true)
			if fallsBack(err) {
				useGoBody(name+arch.gatedSuffix, name+arch.portableSuffix, sym)
				continue
			}
			if err != nil {
				return nil, nil, fmt.Errorf("transform %s (twin that calls the SIMD helpers): %w", f.Name, err)
			}
			levels = append(levels, levelBody{"", sym, text})
		}
		if ov != nil {
			stats.AsmOverrides++
		}
		emit(levels...)
	}
	// Every outlined function must have surfaced in the capture and
	// been transformed; a missing one would silently keep a pure-Go
	// body on an asm GOARCH.
	for _, n := range outlinedNames {
		if !seenSynth[n] {
			return nil, nil, fmt.Errorf("outlined %s: not present in the %s capture", n, arch.name)
		}
	}
	// Every captured fn must leave the loop above either with a TEXT
	// body or registered as a pure-Go fallback. A name that slips
	// both sets has no symbol in this package at all, and — worse —
	// other chunks may already have spelled a direct CALL against it
	// (see calleeSig), a hole that would otherwise surface only as a
	// link error in the consumer build. Each degrade path added to
	// the loop must keep this invariant; the check catches the one
	// that forgets.
	for _, f := range pfns {
		name := f.Name[strings.LastIndex(f.Name, ".")+1:]
		if !textNames[name] && goBodies[name] == "" {
			return nil, nil, fmt.Errorf("%s: dropped by the %s build: neither transformed to asm nor registered as a pure-Go fallback", name, arch.name)
		}
	}

	// ABI0 anchor: reference every pure-Go fallback fn from this
	// package's own asm, so the compiler emits its ABI0 wrapper
	// (symabis marks the fn as asm-referenced). Other chunks' asm
	// CALLs the fn's dotted symbol directly — see calleeSig — and
	// that reference resolves against this wrapper when the fn kept
	// its Go body. Dead code (never jumped to), alive as an object
	// symbol regardless of linker deadcode decisions.
	//
	// Needed ONLY when calleeSig actually emits spelled direct CALLs,
	// i.e. when the import path is plan-9-spellable. An unspellable
	// path (a hyphenated host repo) keeps the gcasmFwd linkname
	// wrappers for every cross-chunk call, so no direct reference to a
	// fallback fn is ever made and the anchor would be pure dead
	// weight — skip it there, and in the root package, which has
	// functions only if it is the only package.
	var names []string
	for n, body := range goBodies {
		if n == body {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	if len(names) > 0 && rel != "" && asmhost.Plan9AsmPathSafe(importPath) {
		asmB.WriteString("// gcasmABI0Keep: asm references forcing ABI0 wrappers for the\n// pure-Go fallback fns, so cross-chunk direct CALLs link.\nTEXT ·gcasmABI0Keep(SB), NOSPLIT, $0-0\n")
		for _, n := range names {
			asmB.WriteString("\tJMP ·" + n + "(SB)\n")
		}
		asmB.WriteString("\n")
		decls = append(decls, declPart{key: "gcasmABI0Keep", text: "\n// gcasmABI0Keep is an assembly-only anchor (see the assembly).\nfunc gcasmABI0Keep()\n\nvar _ = gcasmABI0Keep\n"})
	}

	// Fallback bodies (extracted early: their Go-level FnN references
	// feed the trampoline/linkname sets below).
	var fallbackBodies []declPart
	remoteFallbackLN := map[string]string{} // local FnN name → remote qualified (unspellable owner paths)
	remoteTramp := map[string]string{}      // local FnN name → owner import path (spellable)
	if len(goBodies) > 0 {
		names := slices.Sorted(maps.Keys(goBodies))
		// A package's function bodies may span several files (codegen
		// keeps each below the compiler's line limit), so a body is looked
		// for in every pure file of the package.
		var pureSrcs [][]byte
		for name, data := range pure {
			d := filepath.Dir(name)
			if d == "." {
				d = ""
			}
			if d == rel {
				pureSrcs = append(pureSrcs, data)
			}
		}
		if len(pureSrcs) == 0 {
			return nil, nil, fmt.Errorf("pure source with fallback fn %s not found", names[0])
		}
		for _, n := range names {
			var m, file []byte
			decl := []byte("func " + n + "(")
			bodyRe, err := fnBodyRe(n)
			if err != nil {
				return nil, nil, fmt.Errorf("fallback body %s: %w", n, err)
			}
			for _, src := range pureSrcs {
				if bytes.Contains(src, decl) {
					m, file = bodyRe.Find(src), src
					break
				}
			}
			if m == nil {
				return nil, nil, fmt.Errorf("fallback body %s not extractable", n)
			}
			body := string(m)
			imports, err := importsUsedBy(body, file)
			if err != nil {
				return nil, nil, fmt.Errorf("fallback body %s: %w", n, err)
			}
			renamed := "func " + goBodies[n] + body[len(decl)-1:]
			fallbackBodies = append(fallbackBodies, declPart{key: goBodies[n], text: renamed + "\n\n", imports: imports})
			// Cross-chunk references from Go code. On a plan-9-spellable
			// owner path the reference goes through a LOCAL bodyless
			// decl implemented by a NOSPLIT tail-JMP trampoline to the
			// spelled remote symbol: the compiler then binds the decl to
			// this package's own asm (symabis def) and never sees a
			// declaration of the remote symbol, so no ABI wrapper is
			// emitted under the remote name — the remote's real TEXT
			// (or, for a remote fallback fn, the ABI0 wrapper its own
			// gcasmABI0Keep anchor forces) stays the only ABI0
			// definition (see spelledRemote / pulledRemote). Only an
			// unspellable owner path keeps the bodyless //go:linkname
			// pull: no asm reference can be spelled there, so the pull
			// is the sole reference and the wrapper it induces is the
			// sole ABI0 definition.
			for _, tok := range fnTokRe.FindAllString(body, -1) {
				owner, known := fnOwner[tok]
				if !known || owner == selfPath {
					continue
				}
				if asmhost.Plan9AsmPathSafe(owner) {
					remoteTramp[tok] = owner
					continue
				}
				remoteFallbackLN[tok] = owner + "." + tok
			}
		}
	}

	// Cross-chunk trampolines for the fallback bodies' remote calls
	// (see the collection above). $0 frame, NOSPLIT: the JMP hands the
	// caller's argument frame to the remote unchanged, and the remote's
	// own prologue performs the stack check.
	if len(remoteTramp) > 0 {
		var names []string
		for n := range remoteTramp {
			names = append(names, n)
		}
		sort.Strings(names)
		asmB.WriteString("// Cross-chunk trampolines: local ABI0 entry points the fallback\n// bodies' Go calls bind to; each tail-jumps to the remote fn's spelled\n// symbol (no //go:linkname pull of an asm-referenced symbol).\n")
		for _, n := range names {
			fm := fnSymRe.FindStringSubmatch(n)
			idx, err := strconv.ParseUint(fm[1], 10, 32)
			if err != nil {
				return nil, nil, err
			}
			// The JMP is one more reference than the bodies' CALLs.
			target := remoteName(remoteTramp[n], n, fm[1], callRefs[remoteTramp[n]+"."+n]+1)
			spelledRemote[remoteTramp[n]+"."+n] = true
			fmt.Fprintf(&asmB, "TEXT ·%s(SB), NOSPLIT, $0-%d\n\tJMP %s(SB)\n\n", n, abi0ArgBytes(mod.FuncTypeOf(uint32(idx))), target)
		}
	}

	asmB.WriteString(pool.Emit())
	asmB.WriteString(jt.EmitAsm(arch.name))

	// Decls file: the declarations, in order, after those of the bodies.
	if len(stdlibUsed) > 0 {
		var keys []string
		for k := range stdlibUsed {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			std := "math"
			if strings.HasPrefix(k, "math/bits.") {
				std = "math/bits"
			}
			w := stdlibWrapperTable[k]
			decls = append(decls, declPart{key: w.wrap, text: w.body + "\n", imports: []goImport{{path: std}}})
		}
	}
	// Multi-package output keeps the Module and the helpers in base.
	_, multi := pkgSigs["base"]
	// Go forwards via linkname (fallback fns + cross-package helpers).
	if len(goForwards) > 0 {
		var keys []string
		for k := range goForwards {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			sig := goForwardSig[k]
			var ps, call strings.Builder
			for i, p := range sig.params {
				if i > 0 {
					ps.WriteString(", ")
					call.WriteString(", ")
				}
				tn := goTypeName(p)
				if i == 0 && p == ArgPtr {
					tn = moduleTypeName(rel)
				}
				fmt.Fprintf(&ps, "a%d %s", i, tn)
				fmt.Fprintf(&call, "a%d", i)
			}
			var rets []string
			for _, r := range sig.resultKinds() {
				rets = append(rets, goTypeName(r))
			}
			ret := strings.Join(rets, ", ")
			if len(rets) > 1 {
				ret = "(" + ret + ")"
			}
			if ret != "" {
				ret = " " + ret
			}
			pulledRemote[goForwards[k]] = true
			var fwd strings.Builder
			fmt.Fprintf(&fwd, "//go:linkname gcasmLN%s %s\nfunc gcasmLN%s(%s)%s\n\n", k, goForwards[k], k, ps.String(), ret)
			fmt.Fprintf(&fwd, "func %s(%s)%s {\n\t", k, ps.String(), ret)
			if len(rets) > 0 {
				fwd.WriteString("return ")
			}
			fmt.Fprintf(&fwd, "gcasmLN%s(%s)\n}\n\n", k, call.String())
			decls = append(decls, declPart{key: k, text: fwd.String()})
		}
	}
	// Type descriptor vars.
	if len(types.Names) > 0 {
		decls = append(decls, declPart{key: "gcasmTypePtr", text: "func gcasmTypePtr(v any) uintptr {\n\treturn *(*uintptr)(unsafe.Pointer(&v))\n}\n\n"})
		for i, typ := range types.Names {
			name := fmt.Sprintf("gcasmType%d", i)
			decls = append(decls, declPart{key: name, text: fmt.Sprintf("var %s = gcasmTypePtr((%s)(nil))\n", name, localTypeSpelling(typ, importPath, rel))})
		}
	}
	// Never-returning trap targets, one set per package. Messages match
	// the pure trap helpers. The memory traps (memtrap.go) panic with the
	// helpers' trap values themselves, through the helpers (base's in
	// multi-package output). Only the asm calls them, through their
	// macros: a package declares those its asm calls, or every one when
	// its asm has no macros to tell, but for the trap of a module without
	// atomic accesses, which has no such helper.
	trapOOB, trapUna, helpers := "wasm_trap_memory_oob", "trapUnaligned", pkgSigs[""]
	if multi {
		trapOOB, trapUna, helpers = "Wasm_trap_memory_oob", "TrapUnaligned", pkgSigs["base"]
	}
	_, atomics := helpers[trapUna]
	if multi && rel != "base" {
		trapOOB, trapUna = "base."+trapOOB, "base."+trapUna
	}
	for _, tr := range []struct {
		trap gcasmTrap
		body string
	}{
		{trapMemoryOOB, trapOOB + "()"},
		{trapUnaligned, trapUna + "()"},
		{trapBounds, `panic("wasm: out of bounds access")`},
		{trapIndirectSig, `panic("wasm: indirect call type mismatch")`},
		{trapDivZero, `panic("wasm: integer divide by zero")`},
		{trapOverflow, `panic("wasm: integer overflow")`},
		{trapUnreachable, `panic("wasm: unreachable")`},
	} {
		if _, called := macros[tr.trap.macro]; macros != nil && !called || tr.trap == trapUnaligned && !atomics {
			continue
		}
		decls = append(decls, declPart{key: tr.trap.fn, text: fmt.Sprintf("//go:noinline\nfunc %s() { %s }\n\nvar _ = %s\n\n", tr.trap.fn, tr.body, tr.trap.fn)})
	}

	// Remote fns referenced from the fallback bodies (extracted above):
	// a bare local decl per trampoline (the asm above implements it),
	// and — for unspellable owner paths only — the bodyless linkname
	// pull (plain Go on both sides; chunk import graphs are cyclic).
	remoteDecl := func(k string) (string, error) {
		fm := fnSymRe.FindStringSubmatch(k)
		idx, err := strconv.ParseUint(fm[1], 10, 32)
		if err != nil {
			return "", err
		}
		ft := mod.FuncTypeOf(uint32(idx))
		var sb strings.Builder
		fmt.Fprintf(&sb, "func %s(m %s", k, moduleTypeName(rel))
		for i, pk := range ft.Params {
			fmt.Fprintf(&sb, ", l%d %s", i, goTypeOf(pk))
		}
		sb.WriteString(")")
		var results []string
		for i, r := range ft.Results {
			results = append(results, fmt.Sprintf("r%d %s", i, goTypeOf(r)))
		}
		if len(results) > 0 {
			fmt.Fprintf(&sb, " (%s)", strings.Join(results, ", "))
		}
		return sb.String(), nil
	}
	if len(remoteTramp) > 0 {
		var keys []string
		for k := range remoteTramp {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		// Remote functions referenced from local fallback bodies, reached
		// through the tail-JMP trampolines in the asm file.
		for _, k := range keys {
			d, err := remoteDecl(k)
			if err != nil {
				return nil, nil, err
			}
			decls = append(decls, declPart{key: k, text: d + "\n\n"})
		}
	}
	if len(remoteFallbackLN) > 0 {
		var keys []string
		for k := range remoteFallbackLN {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		// Remote functions referenced from local fallback bodies on an
		// import path plan 9 asm cannot spell (Go-to-Go via linkname).
		for _, k := range keys {
			d, err := remoteDecl(k)
			if err != nil {
				return nil, nil, err
			}
			pulledRemote[remoteFallbackLN[k]] = true
			decls = append(decls, declPart{key: k, text: fmt.Sprintf("//go:linkname %s %s\n%s\n\n", k, remoteFallbackLN[k], d)})
		}
	}
	if conflicts := crossChunkPullConflicts(pulledRemote, spelledRemote); len(conflicts) > 0 {
		return nil, nil, fmt.Errorf("%s/%s: cross-chunk symbols both //go:linkname-pulled and asm-referenced in one package (the compiler would emit a DUPOK ABI0 wrapper that can shadow the remote TEXT): %s", pkgOrRoot(rel), arch.name, strings.Join(conflicts, ", "))
	}
	// Per-function pure fallbacks (signatures ABIInternal cannot
	// register-assign).
	decls = append(decls, fallbackBodies...)

	// O(1) jump-table support: table vars + the init that fills them
	// by scanning for the pad signatures (see jumppad.go).
	if jtGo := jt.EmitGo(arch.name); jtGo != "" {
		decls = append(decls, declPart{key: "gcasmJT", text: "\n// Jump-table dispatch tables, filled at init by signature scan.\n\n" + jtGo})
	}

	// The build tag pins GOARCH explicitly: the bundle uses bare
	// arch filenames (amd64.s/arm64.s), which — having no prefix
	// before the arch — get NO implicit GOARCH constraint from the
	// name (Go 1.4+ only auto-tags files with a non-empty prefix).
	// The tag matches the plain `//go:build <arch>` one on the decls and
	// keepalive files below.
	constraint := asmhost.AsmConstraint(mod, arch.name)
	head := "//go:build " + constraint + "\n\n#include \"textflag.h\"\n#include \"funcdata.h\"\n"
	if len(fieldConsts) > 0 {
		head += "#include \"go_asm.h\"\n"
	}
	// compactAsm adds the macros that name what the instructions repeat.
	asm := &pkgAsm{head: head, text: compactAsm(asmB.String(), macros), macros: macros}
	pd := &pkgDecls{constraint: constraint, pkgName: pkgNameOf(rel, pure), parts: decls, helpers: slices.Collect(maps.Keys(helperNums))}
	if multi && rel != "base" {
		pd.baseImport = importPath + "/base"
	}
	return asm, pd, nil
}

// pkgAsm is the assembly of one package for one architecture: the head of
// <arch>.s, and the text with the macros it uses, for the file that <arch>.s
// includes (see asmhost.Stub).
type pkgAsm struct {
	head, text string
	macros     asmMacros
}

// writeAsm adds to out the assembly files of one package, whose files are
// named with prefix. The macros that every architecture defines alike go
// once into macros.h, where that makes the files shorter; the others go
// before the text that uses them. A package that is alone (no prefix) gets
// no such file: without the paths of other packages in its symbols, it would
// save a few bytes.
func writeAsm(out map[string][]byte, prefix string, byArch map[string]*pkgAsm) {
	type define struct{ macro, sym string }
	archs := map[define]int{}
	for _, asm := range byArch {
		for macro, sym := range asm.macros {
			archs[define{macro, sym}]++
		}
	}
	shared := asmMacros{}
	for d, n := range archs {
		if n == len(byArch) {
			shared[d.macro] = d.sym
		}
	}
	const include = "#include \"macros.h\"\n"
	// Each file may keep the line that is blank after its macros.
	defines := shared.defines()
	share := prefix != "" && (len(byArch)-1)*len(defines) > len(byArch)*(len(include)+1)
	if share {
		out[prefix+"macros.h"] = []byte(defines)
	}
	for arch, asm := range byArch {
		name, head, macros := prefix+arch+".s", asm.head, asm.macros
		if share {
			head += include
			macros = maps.Clone(macros)
			maps.DeleteFunc(macros, func(macro, _ string) bool { _, ok := shared[macro]; return ok })
		}
		// A package without a body of its own has the head alone, and no
		// file to include: a writer may leave an empty file out.
		if body := macros.defines() + asm.text; body != "" {
			out[asmhost.BodyFile(name)] = []byte(body)
			head = asmhost.Stub(name, head)
		}
		out[name] = []byte(head)
	}
}

// declPart is one declaration of a package's decls file. key names what it
// declares, unique in the package: the identifier, or a name for a block of
// them. imports lists what text uses besides unsafe and base.
type declPart struct {
	key, text string
	imports   []goImport
}

// goImport is one import of a Go file: the package's path, and the name the
// file gives it, if any.
type goImport struct{ path, name string }

// importsUsedBy returns those imports of file, a Go file, that body, a
// function of it, uses.
func importsUsedBy(body string, file []byte) ([]goImport, error) {
	const mode = parser.SkipObjectResolution
	f, err := parser.ParseFile(token.NewFileSet(), "", file, parser.ImportsOnly|mode)
	if err != nil {
		return nil, err
	}
	fn, err := parser.ParseFile(token.NewFileSet(), "", "package p\n\n"+body, mode)
	if err != nil {
		return nil, err
	}
	used := map[string]bool{}
	ast.Inspect(fn, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok {
				used[id.Name] = true
			}
		}
		return true
	})
	var imports []goImport
	for _, s := range f.Imports {
		p, err := strconv.Unquote(s.Path.Value)
		if err != nil {
			return nil, err
		}
		imp, name := goImport{path: p}, path.Base(p)
		if s.Name != nil {
			imp.name, name = s.Name.Name, s.Name.Name
		}
		if used[name] {
			imports = append(imports, imp)
		}
	}
	return imports, nil
}

// pkgDecls is what one package's decls files declare for one architecture.
type pkgDecls struct {
	// constraint is the files' build constraint, a conjunction.
	constraint string
	pkgName    string
	// baseImport is the import path of base, which a package other than
	// base imports in multi-package output.
	baseImport string
	parts      []declPart
	// helpers are the helpers of other packages that the package's assembly
	// calls, in no order.
	helpers []string
}

// writeDecls adds to out the decls files of one package, whose files are
// named with prefix, from what each architecture's build declares. A
// declaration every architecture makes alike goes once into decls.go, built
// for all of them; the others go into decls_<arch>.go. Each architecture
// compiles the same declarations as when each had a file of its own.
func writeDecls(out map[string][]byte, prefix string, byArch map[string]*pkgDecls) {
	var specs []archSpec
	for _, spec := range archSpecs {
		if byArch[spec.name] != nil {
			specs = append(specs, spec)
		}
	}
	// shared maps the key of each declaration every architecture makes to
	// its text.
	shared := map[string]string{}
	if len(specs) > 1 {
		for _, p := range byArch[specs[0].name].parts {
			shared[p.key] = p.text
		}
		for _, spec := range specs[1:] {
			alike := map[string]bool{}
			for _, p := range byArch[spec.name].parts {
				if text, ok := shared[p.key]; ok && text == p.text {
					alike[p.key] = true
				}
			}
			for k := range shared {
				if !alike[k] {
					delete(shared, k)
				}
			}
		}
	}
	isShared := func(p declPart) bool {
		text, ok := shared[p.key]
		return ok && text == p.text
	}
	if len(shared) > 0 {
		var parts []declPart
		tags := make([]string, len(specs))
		for i, spec := range specs {
			// Each tag is a conjunction, which binds tighter than ||.
			tags[i] = byArch[spec.name].constraint
		}
		for _, p := range byArch[specs[0].name].parts {
			if isShared(p) {
				parts = append(parts, p)
			}
		}
		out[prefix+"decls.go"] = renderDecls(strings.Join(tags, " || "), byArch[specs[0].name], parts)
	}
	for _, spec := range specs {
		var parts []declPart
		for _, p := range byArch[spec.name].parts {
			if !isShared(p) {
				parts = append(parts, p)
			}
		}
		if len(parts) > 0 {
			out[prefix+"decls_"+spec.name+".go"] = renderDecls(byArch[spec.name].constraint, byArch[spec.name], parts)
		}
	}
}

// renderDecls renders a decls file built under buildTag that holds parts,
// declarations of the package pd describes.
func renderDecls(buildTag string, pd *pkgDecls, parts []declPart) []byte {
	var b strings.Builder
	b.WriteString("//go:build " + buildTag + "\n\n")
	b.WriteString("// Code generated by wasm2go (gcasm backend). DO NOT EDIT.\n\n")
	b.WriteString("package " + pd.pkgName + "\n\n")
	// unsafe is always imported: gcasmTypePtr needs it, and the
	// //go:linkname forwards require it in scope. Chunk packages
	// reference the shared Module type as base.Module.
	imports := []goImport{{path: "unsafe"}}
	for _, p := range parts {
		for _, imp := range p.imports {
			if imp.path != pd.baseImport && !slices.Contains(imports, imp) {
				imports = append(imports, imp)
			}
		}
	}
	slices.SortFunc(imports, func(a, b goImport) int {
		return cmp.Or(cmp.Compare(a.path, b.path), cmp.Compare(a.name, b.name))
	})
	b.WriteString("import (\n")
	for _, imp := range imports {
		b.WriteString("\t")
		if imp.name != "" {
			b.WriteString(imp.name + " ")
		}
		fmt.Fprintf(&b, "%q\n", imp.path)
	}
	if pd.baseImport != "" {
		fmt.Fprintf(&b, "\n\tbase %q\n", pd.baseImport)
	}
	b.WriteString(")\n\nvar _ = unsafe.Pointer(nil)\n\n")
	if pd.baseImport != "" {
		b.WriteString("var _ = base.Module{}\n\n")
	}
	for _, p := range parts {
		b.WriteString(p.text)
	}
	return []byte(b.String())
}

// moduleTypeName spells the Module pointer type from inside a chunk
// package (base.Module) or the root package (Module).
func moduleTypeName(rel string) string {
	if rel == "" || rel == "base" {
		return "*Module"
	}
	return "*base.Module"
}

func goTypeName(k ArgKind) string {
	switch k {
	case ArgRef:
		return "any"
	case ArgV128:
		return "[2]uint64"
	case ArgI64:
		return "int64"
	case ArgF32:
		return "float32"
	case ArgF64:
		return "float64"
	case ArgPtr:
		return "uintptr"
	case ArgU32:
		return "uint32"
	}
	return "int32"
}

// pkgNameOf finds the package clause used by the pure sources of rel.
func pkgNameOf(rel string, pure map[string][]byte) string {
	for name, data := range pure {
		d := filepath.Dir(name)
		if d == "." {
			d = ""
		}
		if d != rel || !strings.HasSuffix(name, ".go") {
			continue
		}
		for _, ln := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(ln, "package ") {
				return strings.TrimSpace(strings.TrimPrefix(ln, "package "))
			}
		}
	}
	if rel == "" {
		return "pkg"
	}
	return filepath.Base(rel)
}

// localTypeSpelling rewrites a captured type string (import-path
// qualified) into the in-package spelling.
func localTypeSpelling(typ, importPath, rel string) string {
	if rel == "" || rel == "base" {
		// Single-package root (importPath.Module) or base itself.
		typ = strings.ReplaceAll(typ, importPath+"/base.", "")
		return strings.ReplaceAll(typ, importPath+".", "")
	}
	typ = strings.ReplaceAll(typ, importPath+"/base.", "base.")
	selfPath := importPath + "/" + rel
	return strings.ReplaceAll(typ, selfPath+".", "")
}

// crossChunkPullConflicts returns, sorted, the qualified symbols a
// package both declares through a bodyless //go:linkname pull and
// references from its own asm by spelled name. The set must be empty:
// see the spelledRemote / pulledRemote comment in buildPkg.
func crossChunkPullConflicts(pulled, spelled map[string]bool) []string {
	var out []string
	for sym := range pulled {
		if spelled[sym] {
			out = append(out, sym)
		}
	}
	sort.Strings(out)
	return out
}

// compactAsm is asm in the form the bundle ships:
//
//   - without the tab each instruction line starts with, from which the
//     assembler takes no meaning and which is a byte of every one of a
//     bundle's millions of lines;
//   - with the instructions and labels of each function's body joined on
//     lines, separated by semicolons. The linker's line table (pcln) holds
//     an entry wherever the source line changes, two bytes for every
//     instruction that has a line of its own: a tenth of a large bundle's
//     machine code. What goes is the line of an instruction within its
//     function, in a traceback or a profile by line; the function and the
//     address stay;
//   - with what these repeat named by macros, where that makes the file
//     shorter, and without blanks the assembler does not need (see
//     asmText). The macros are added to macros, for the file's header to
//     define; a file without macros (nil) has its instructions as they
//     are.
//
// A body is the lines after a TEXT line up to an empty one. A body that
// holds a comment, a preprocessor line or a continued line (assembly a
// module's own project supplies may) keeps all its lines as they are.
//
// Nothing here is written for go vet: the text is the body of an assembly
// file, which vet's analyzers do not read (see asmhost.Stub).
func compactAsm(asm string, macros asmMacros) string {
	lines := strings.Split(asm, "\n")
	// bodies[i] is the body whose TEXT line is lines[i]: the index after
	// its last line, and whether its lines can be joined.
	type body struct {
		end      int
		joinable bool
	}
	bodies := map[int]body{}
	for i := 0; i < len(lines); i++ {
		if !strings.HasPrefix(strings.TrimPrefix(lines[i], "\t"), "TEXT ") {
			continue
		}
		// A block comment the TEXT line opens runs into the body.
		bd := body{end: i + 1, joinable: !strings.Contains(lines[i], "/*")}
		for ; bd.end < len(lines) && lines[bd.end] != ""; bd.end++ {
			l := strings.TrimSpace(lines[bd.end])
			if strings.HasPrefix(l, "TEXT ") {
				break
			}
			if strings.HasPrefix(l, "#") || strings.Contains(l, "//") || strings.Contains(l, "/*") || strings.Contains(l, "*/") || strings.HasSuffix(l, "\\") {
				bd.joinable = false
			}
		}
		bodies[i] = bd
		i = bd.end - 1
	}
	for i := range lines {
		lines[i] = strings.TrimPrefix(lines[i], "\t")
	}

	var text *asmText // the lines of the joinable bodies, if macros can name them
	if macros != nil {
		text = newAsmText()
		rest := []string{macros.defines()}
		for i := 0; i < len(lines); i++ {
			rest = append(rest, lines[i])
			if bd := bodies[i]; bd.joinable {
				for _, l := range lines[i+1 : bd.end] {
					text.add(l)
				}
				i = bd.end - 1
			}
		}
		text.reserve(strings.Join(rest, "\n"))
		text.nameRepeats(macros)
	}

	var b strings.Builder
	b.Grow(len(asm))
	for i := 0; i < len(lines); i++ {
		b.WriteString(lines[i])
		bd, ok := bodies[i]
		if !ok {
			if i < len(lines)-1 {
				b.WriteByte('\n')
			}
			continue
		}
		b.WriteByte('\n')
		sep := byte('\n')
		if bd.joinable {
			sep = ';'
		}
		for j := i + 1; j < bd.end; j++ {
			if j > i+1 {
				b.WriteByte(sep)
			}
			if text != nil && bd.joinable {
				text.writeNext(&b)
			} else {
				b.WriteString(lines[j])
			}
		}
		if bd.end > i+1 {
			b.WriteByte('\n')
		}
		i = bd.end - 1
	}
	return b.String()
}
