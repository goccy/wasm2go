package codegen

import (
	"fmt"
	"go/ast"
	"go/token"
	"math"
	"slices"
	"sort"
	"strconv"

	"github.com/goccy/wasm2go/internal/emit"
	"github.com/goccy/wasm2go/internal/ssa"
	"github.com/goccy/wasm2go/internal/wasm"
)

// ssaEmitter carries the codegen state needed during SSA emission
// (helper registration into translator.helpers, multi-package vs
// single-package qualifier choice, etc).
type ssaEmitter struct {
	// mem64: the module memory uses 64-bit addressing; memory access
	// emission casts addresses to uint64 instead of uint32 and the
	// size/grow/bulk helpers switch to their 64-bit variants.
	mem64 bool
	t     *translator
	// vectorTests: the accesses of vectors are tested as those of scalars
	// are, which only holds in the assembly that is made from the SSA form
	// (testAccesses). In Go bodies their helpers test them.
	vectorTests bool
	// memBaseHoisted is set (per function) when the function contains
	// wasm memory loads/stores: memBasePtrExpr then resolves to the
	// hoisted `mBase` local instead of the `m.M` field, and the
	// emitters insert `mBase = m.M` refreshes after every value whose
	// evaluation could run memory.grow. See emitFuncBody.
	memBaseHoisted bool
	// memGuardPlan (per function) is memGuardCoverage's plan of the
	// memory64 bounds checks: the accesses whose check an earlier one
	// implies, and those whose loop's entry edges check them. It is
	// computed once over the function's dominator tree because the
	// emitters visit blocks in their own order (and duplicate some), so
	// "did a covering check run on every path here" cannot be answered at
	// the emission point.
	memGuardPlan memPlans
	// aligned (per function) is the result of alignedAtomics, computed once
	// for the same reason.
	aligned map[ssa.ValueID]bool

	// spinHeaders maps the loop headers (per function) that need a
	// spinRelax preemption guard to their guard mask (interval-1, see
	// spinGuardMask); spinGuardEmitted records that at least one guard
	// statement was actually emitted, gating the __spinGuard counter
	// declaration. See spinguard.go.
	spinHeaders      map[ssa.BlockID]int
	spinGuardEmitted bool

	// The step budget (per function, see steps.go): the blocks where the
	// function takes a step, whether it tests its count at its entry, and
	// whether it keeps a count at all.
	stepBlocks   map[ssa.BlockID]bool
	stepsAtEntry bool
	stepsOn      bool

	// catchExcVar is the Go variable holding the *wasmExc currently being
	// handled, set while the structured emitter renders an EH catch handler
	// region so OpCatchArg can read its operand slots. Empty outside a
	// handler.
	catchExcVar string

	// excVarOfRegion maps a try region to the Go variable holding its caught
	// *wasmExc. Handlers nest, so a `rethrow l` can name an OUTER region's
	// exception while an inner handler's catchExcVar is current; throwStmt
	// resolves Block.RethrowRegion through this map. Both emit paths register
	// their per-region variables here (structured: __exc<entryID>; trampoline:
	// __excR<entryID>). Reset per function.
	excVarOfRegion map[*ssa.TryRegion]string

	// simdCalls / simdConsts mark the AST nodes carrying v128 values for
	// the scalarization pass (simd_scalarize.go). Recorded from the SSA
	// types at emission — the pass itself never guesses from names.
	// Reset per function.
	simdCalls  map[*ast.CallExpr]simdCallMark
	simdConsts map[*ast.CompositeLit]bool
	// curFn is the function whose body is being emitted.
	curFn *ssa.Func

	// untypedInts (per function) lets the emitter write integer
	// constants without their conversion where the position gives them
	// their type, and convert to unsigned without the ui32/ui64 helpers
	// where the operand is never constant (see untypedInt). emitFuncBody
	// sets it from the function's SSA: false when the function has SIMD
	// values, whose passes read those spellings from the AST. It is a
	// field because the emitters decide per operand and the answer is a
	// property of the whole function; the zero value keeps the typed
	// spellings for emitOp calls outside emitFuncBody.
	untypedInts bool
}

// simdCallMark records, for one emitted SIMD helper call, which
// argument positions carry a v128 value and whether the result does.
type simdCallMark struct {
	name    string // helper name as emitted (simd_<op>)
	resV128 bool
	mem     bool // OpSimdMemCall: touches linear memory (load/store/lane)
	args    []bool
}

// newSSAEmitter constructs an emitter bound to a translator. nil t
// is allowed for unit tests that don't need helper registration.
func newSSAEmitter(t *translator) *ssaEmitter {
	em := &ssaEmitter{t: t}
	if t != nil && t.mod != nil {
		em.mem64 = t.mod.Memory64()
	}
	return em
}

// emitSSAFuncBody converts an ssa.Func into the Go-AST body for one
// translated function.
//
// Strategy (baseline goto/label form; the structured reconstruction in
// emitStructured runs first and is preferred when applicable):
//
//   - Hoist every multiply-referenced value into a `var vN T` declared
//     at function top, assigned where the value is computed. Single-use
//     values are inlined into the user site.
//   - Each block becomes a labeled section, a small one in the arm of the if
//     or switch that alone goes to it. Plain transitions emit a `goto LN`. If
//     blocks emit `if <cond> { goto Lthen }; goto Lelse`. Ret blocks emit
//     `return <vals...>`. Unreachable blocks are skipped.
//   - Phis at block entry lower to assignments at the END of each
//     predecessor block, BEFORE the goto / branch. Phi result is the
//     pre-declared variable; argument is the predecessor-specific value.
//
// Returns an error if the function uses an SSA feature this emitter
// can't yet handle; Translate surfaces that as a build failure.
func emitSSAFuncBody(f *ssa.Func) (*ast.BlockStmt, error) {
	return newSSAEmitter(nil).emitFuncBody(f)
}

// emitFuncBody is the method form that accepts a translator pointer.
// Callers pass t so helper registrations (e.g. mload32) propagate to
// the output's import / helper list.
func (em *ssaEmitter) emitFuncBody(f *ssa.Func) (*ast.BlockStmt, error) {
	// The SIMD marks are per-function state for the scalarization pass.
	em.simdCalls = nil
	em.simdConsts = nil
	em.curFn = f
	em.untypedInts = !funcHasSimd(f)
	em.spinHeaders = spinGuardHeaders(f)
	em.spinGuardEmitted = false
	em.planSteps(f)
	// Hoist the linear-memory base pointer into a function-level local
	// when the function touches memory at all. `m.M` is a Module FIELD,
	// so the Go compiler must conservatively reload it after every
	// unsafe store (any store may alias the field) and every call; as a
	// LOCAL whose address never escapes, `mBase` stays in a register
	// across stores, and only the sites that can actually run
	// memory.grow — calls and memory.grow itself, the only operations
	// that ever relocate the backing array — re-read it. The refresh
	// statements are inserted by both block emitters right after each
	// such value; see maybeMemBaseRefresh.
	// Shared memories route plain accesses through module-aware helpers
	// (no raw base pointer at the access site), so hoisting mBase would
	// only leave an unused local behind.
	em.memBaseHoisted = funcTouchesMemory(f)
	em.memGuardPlan = em.memGuardCoverage(f)
	em.aligned = em.alignedAtomics(f)

	// EH in multi-package output: the wasmExc type + wasm_catch helper live in
	// the base package (exported as WasmExc / Wasm_catch); the generated body
	// references them cross-package (base.WasmExc, base.Wasm_catch). Wired via
	// wasmExcTypeExpr / helperRef, so no gate here.

	// Prefer structured reconstruction (if/else, straight-line — no
	// goto/label). emitStructured returns ok=false for any CFG shape
	// it cannot cleanly structure (loops, irreducible, ambiguous
	// joins); those fall through to the goto-based emitMultiBlock,
	// which handles every shape and is the proven baseline.
	body, err := func() (*ast.BlockStmt, error) {
		if body, ok := em.emitStructured(f); ok {
			if em.t != nil && em.t.memMetrics != nil {
				em.t.memMetrics.StructuredFuncs++
			}
			return body, nil
		}
		if em.t != nil && em.t.memMetrics != nil {
			em.t.memMetrics.GotoFuncs++
		}
		return em.emitMultiBlock(f)
	}()
	if err != nil {
		return nil, err
	}
	if em.memBaseHoisted {
		decl := &ast.AssignStmt{
			Tok: token.DEFINE,
			Lhs: []ast.Expr{newID(memBaseLocal)},
			Rhs: []ast.Expr{&ast.SelectorExpr{X: newID("m"), Sel: newID("M")}},
		}
		// The scalarizer's chases may consume EVERY inline access (a
		// fused region internalizes whole scale chains), leaving the
		// hoisted base otherwise unused.
		keep := &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{newID("_")},
			Rhs: []ast.Expr{newID(memBaseLocal)},
		}
		body.List = append([]ast.Stmt{decl, keep}, body.List...)
	}
	if prologue := em.stepsPrologue(); len(prologue) > 0 {
		body.List = append(prologue, body.List...)
	}
	if em.spinGuardEmitted {
		// The guard statements always increment the counter, so no
		// blank-use is needed.
		body.List = append([]ast.Stmt{&ast.DeclStmt{Decl: &ast.GenDecl{
			Tok: token.VAR,
			Specs: []ast.Spec{&ast.ValueSpec{
				Names: []*ast.Ident{newID(spinGuardLocal)},
				Type:  newID("uint32"),
			}},
		}}}, body.List...)
	}
	// In mutable-locals mode (try functions), declared (non-param) locals are
	// mutable Go vars `lN`, zero-initialised to match wasm's zeroed locals.
	// Params already exist as function arguments `l0..`.
	if f.MutableLocals {
		nParams := len(f.Sig.Params)
		var decls []ast.Stmt
		for i := nParams; i < len(f.LocalTypes); i++ {
			name := fmt.Sprintf("l%d", i)
			decls = append(decls, &ast.DeclStmt{Decl: &ast.GenDecl{
				Tok: token.VAR,
				Specs: []ast.Spec{&ast.ValueSpec{
					Names: []*ast.Ident{newID(name)},
					Type:  goTypeForSSAType(f.LocalTypes[i]),
				}},
			}})
			// Blank-use so a write-only or unused local does not trip Go's
			// "declared and not used" (matches the hoisted-var handling).
			decls = append(decls, &ast.AssignStmt{
				Tok: token.ASSIGN,
				Lhs: []ast.Expr{newID("_")},
				Rhs: []ast.Expr{newID(name)},
			})
		}
		body.List = append(decls, body.List...)
	}
	// Carry v128 values as scalar pairs so they ride the register ABI —
	// see simd_scalarize.go. Function parameters of v128 type (fallback
	// functions only) stay arrays and are bridged at each use.
	paramsV128 := map[string]bool{}
	for i, p := range f.Sig.Params {
		if p == ssa.TypeV128 {
			paramsV128[fmt.Sprintf("l%d", i)] = true
		}
	}
	em.scalarizeSimd(body, paramsV128)
	shareVars(body)
	compactVarDecls(body)
	flattenElse(body)
	simplifyJumps(body)
	return body, nil
}

// spinGuardLocal is the per-function iteration counter the spinRelax
// guard advances. Like mBase, the name cannot collide with generated
// value names (v<N>), parameters (l<N>), or phi temps.
const spinGuardLocal = "__spinGuard"

// spinGuardStmts renders the per-iteration preemption guard of a bare
// atomic spin loop (see spinguard.go):
//
//	__spinGuard++
//	if __spinGuard&<mask> == 0 { spinRelax() }
//
// The hot path is an increment and a not-taken branch — cheap enough
// for a spin that mostly loses the race by a few iterations. The cold
// call is the preemption point (its prologue runs the stack check, so
// a stop-the-world waits at most the time budget spinGuardMask
// derives the mask from) and hands the core over when the wait is
// genuinely long. An unconditional call per iteration measured ~40%
// decode overhead at n_threads=8: eight workers calling
// runtime.Gosched at spin rate serialize on sched.lock, and the call
// round-trip alone showed ~15% — the counter keeps both off the hot
// path.
func (em *ssaEmitter) spinGuardStmts(mask int) []ast.Stmt {
	em.spinGuardEmitted = true
	em.useHelper("spinRelax")
	return []ast.Stmt{
		&ast.IncDecStmt{X: newID(spinGuardLocal), Tok: token.INC},
		&ast.IfStmt{
			Cond: &ast.BinaryExpr{
				X: &ast.BinaryExpr{
					X:  newID(spinGuardLocal),
					Op: token.AND,
					Y:  &ast.BasicLit{Kind: token.INT, Value: strconv.Itoa(mask)},
				},
				Op: token.EQL,
				Y:  &ast.BasicLit{Kind: token.INT, Value: "0"},
			},
			Body: &ast.BlockStmt{List: []ast.Stmt{
				&ast.ExprStmt{X: &ast.CallExpr{Fun: em.helperRef("spinRelax")}},
			}},
		},
	}
}

// memBaseLocal is the name of the per-function hoisted copy of m.M.
// It cannot collide with generated value names (v<N>), parameters
// (l<N>), or phi temps (t<N>_...).
const memBaseLocal = "mBase"

// funcTouchesMemory reports whether f contains any linear-memory load
// or store — the ops whose emission goes through memBasePtrExpr. Any
// such op is force-hoisted (loads) or emitted as its own statement
// (stores), so a true here guarantees the hoisted local is used and a
// false guarantees it is not declared.
func funcTouchesMemory(f *ssa.Func) bool {
	for _, blk := range f.Blocks {
		for _, v := range blk.Values {
			switch v.Op {
			case ssa.OpLoad8U, ssa.OpLoad8S, ssa.OpLoad16U, ssa.OpLoad16S,
				ssa.OpLoad32, ssa.OpLoad32U, ssa.OpLoad32S, ssa.OpLoad64,
				ssa.OpLoadF32, ssa.OpLoadF64,
				ssa.OpStore8, ssa.OpStore16, ssa.OpStore32, ssa.OpStore64,
				ssa.OpStoreF32, ssa.OpStoreF64:
				return true
			}
		}
	}
	return false
}

// opCanGrowMemory reports whether evaluating v can run memory.grow —
// the ONLY operation that relocates the linear-memory backing array
// and rewrites m.M. Guest calls (direct/indirect) can grow
// transitively; import calls can re-enter the module from host code;
// OpMemGrow is the grow itself. Everything else — loads, stores,
// arithmetic, pure helpers (div/rot/float), memory.size, and the
// memory.copy/fill builtins (which move bytes but never resize) —
// cannot. An atomic op lets this thread see that another one grew the
// memory, which is a shared one then and does not move.
func opCanGrowMemory(op ssa.Op) bool {
	return op.MayGrowMemory() && op != ssa.OpAtomicCall
}

// maybeMemBaseRefresh appends `mBase = m.M` to stmts when the just-
// emitted value can have grown (and therefore relocated) the linear
// memory. No-op when the function has no hoisted base.
func (em *ssaEmitter) maybeMemBaseRefresh(stmts []ast.Stmt, v *ssa.Value) []ast.Stmt {
	if !em.memBaseHoisted || !opCanGrowMemory(v.Op) {
		return stmts
	}
	return append(stmts, &ast.AssignStmt{
		Tok: token.ASSIGN,
		Lhs: []ast.Expr{newID(memBaseLocal)},
		Rhs: []ast.Expr{&ast.SelectorExpr{X: newID("m"), Sel: newID("M")}},
	})
}

// emitMultiBlock handles multi-block CFGs using a goto/label form.
//
// Algorithm:
//  1. For each value with ≥1 use OR side-effecting OR a phi, declare a
//     `var vN T` hoisted to function top, and assign at definition site
//     (or at predecessor-block-end for phis).
//  2. Emit the blocks along the dominator tree (see emitFrom). For each
//     block: emit `L<id>:` followed by a do-nothing statement (Go's `;`),
//     each value's assignment, the phi-assign hooks for each successor's
//     phis where this block is the pred, and the terminator (`goto`,
//     `if/goto`, `return`).
func (em *ssaEmitter) emitMultiBlock(f *ssa.Func) (*ast.BlockStmt, error) {
	if f.Entry == nil {
		return nil, fmt.Errorf("ssa emit: func %s has no entry block", f.Name)
	}

	usage := emit.ComputeValueUsage(f)
	hoist := emit.ComputeHoist(f, usage)

	body := &ast.BlockStmt{}

	// stagedPhi is the subset of phis whose edge-copies need a
	// parallel-copy staging temp (because on some incoming edge a
	// sibling phi's right-hand side reads a phi assigned on that same
	// edge — the classic loop back-edge swap hazard). Phis NOT in this
	// set get a plain direct `vN = rhs` copy with no temp.
	stagedPhi := emit.ComputeStagedPhis(f, hoist)

	// 1. var declarations for every hoisted value. A trailing
	// `_ = vN` is emitted only when the value has no reader at all
	// (genuinely the unreachable-branch corner case) so the common
	// path stays free of that noise — the emitted Go then faithfully
	// mirrors the optimised SSA. Phis that need staging additionally
	// get a `__phiN` temp declared at function scope (declaring it
	// here, not via inline `:=`, keeps it legal across the goto
	// layout).
	for _, id := range sortedValueIDs(hoist) {
		v := f.Values[id]
		body.List = append(body.List, &ast.DeclStmt{Decl: &ast.GenDecl{
			Tok: token.VAR,
			Specs: []ast.Spec{&ast.ValueSpec{
				Names: []*ast.Ident{newID(varNameForValue(v))},
				Type:  goTypeForSSAType(v.Type),
			}},
		}})
		// Force a blank-use read on every hoisted var. Without it, Go's
		// "declared and not used" check fires for values whose SSA-side
		// users all happen to land in unreachable / pruned blocks
		// (e.g. a phi whose only consumer is in a panic-terminated
		// branch the emitter omits). The blank-use is free at runtime
		// — the Go compiler folds it away — and trades a tiny bit of
		// source noise for a generator that's robust against every
		// post-opt CFG shape. (compactVarDecls later keeps it only for
		// the variables nothing reads.)
		body.List = append(body.List, &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{newID("_")},
			Rhs: []ast.Expr{newID(varNameForValue(v))},
		})
		if v.Op == ssa.OpPhi && stagedPhi[v.ID] {
			body.List = append(body.List, &ast.DeclStmt{Decl: &ast.GenDecl{
				Tok: token.VAR,
				Specs: []ast.Spec{&ast.ValueSpec{
					Names: []*ast.Ident{newID(phiTempName(v))},
					Type:  goTypeForSSAType(v.Type),
				}},
			}})
			body.List = append(body.List, &ast.AssignStmt{
				Tok: token.ASSIGN,
				Lhs: []ast.Expr{newID("_")},
				Rhs: []ast.Expr{newID(phiTempName(v))},
			})
		}
	}

	// 2. Emit each block.
	// Use a recursive expression-emit helper that returns an
	// expression for any value (inlined sub-expression for non-hoisted,
	// variable reference for hoisted).
	var emitExpr func(v *ssa.Value) (ast.Expr, error)
	emitExpr = func(v *ssa.Value) (ast.Expr, error) {
		if v == nil {
			return nil, fmt.Errorf("ssa emit: nil value")
		}
		if hoist[v.ID] {
			return newID(varNameForValue(v)), nil
		}
		return em.emitOp(v, emitExpr)
	}

	ec := &emitCtx{
		f: f, hoist: hoist, stagedPhi: stagedPhi, emitExpr: emitExpr,
		merges: map[ssa.BlockID][]*ssa.Block{}, lines: map[ssa.BlockID]int{}, depth: 1,
	}
	idom, order := ssa.DominatorTree(f)
	for _, b := range slices.Backward(order) {
		// One for its label or end, two for each arm, and the copies.
		ec.lines[b.ID] += max(1, 2*len(b.Succs)-1)
		for _, v := range b.Values {
			if hoist[v.ID] || v.HasSideEffect() {
				ec.lines[b.ID]++
			}
		}
		for _, e := range b.Succs {
			for _, v := range e.Block.Values {
				if v.Op == ssa.OpPhi && e.Index < len(v.Args) && v.Args[e.Index] != v {
					ec.lines[b.ID]++
					if stagedPhi[v.ID] {
						ec.lines[b.ID]++
					}
				}
			}
		}
		if b == f.Entry {
			break
		}
		up := idom[b.ID].ID
		ec.lines[up] += ec.lines[b.ID]
		if !ec.enteredOnce(b) {
			ec.merges[up] = append(ec.merges[up], b)
		}
	}
	if err := em.emitFrom(f.Entry, &body.List, ec); err != nil {
		return nil, err
	}
	return body, nil
}

// emitCtx carries the per-function state of the goto emitter.
type emitCtx struct {
	f         *ssa.Func
	hoist     map[ssa.ValueID]bool
	stagedPhi map[ssa.ValueID]bool
	emitExpr  func(*ssa.Value) (ast.Expr, error)
	// merges has the blocks that are not enteredOnce, by the block that
	// immediately dominates them, the last in reverse postorder first.
	merges map[ssa.BlockID][]*ssa.Block
	// lines is about how many lines the blocks take that a block dominates.
	lines map[ssa.BlockID]int
	// depth is how many statement lists the current one is in, with itself.
	depth int
}

// enteredOnce reports whether one edge is the only way into b.
func (ec *emitCtx) enteredOnce(b *ssa.Block) bool {
	return len(b.Preds) == 1 && b != ec.f.Entry
}

// inPlace reports whether b, a block that is enteredOnce, from an arm of a
// statement of the current list, is put into that arm. Each of its lines then
// has a tab more, but there is no `goto L` in the arm and no `L:` in the list,
// which take 2*depth+10 bytes with their tabs and newlines. So the output gets
// smaller, and no block is nested deeply.
func (ec *emitCtx) inPlace(b *ssa.Block) bool {
	return ec.lines[b.ID] <= 2*ec.depth+10
}

// emitFrom appends b and every block that it dominates to out: in the list of
// the block that immediately dominates it, or in the arm it is entered from
// (see inPlace). Every goto to a block comes from a block that its immediate
// dominator dominates too, which is in the same list or in one inside it, so it
// does not jump into a list.
func (em *ssaEmitter) emitFrom(b *ssa.Block, out *[]ast.Stmt, ec *emitCtx) error {
	for rest := []*ssa.Block{b}; len(rest) > 0; {
		b := rest[len(rest)-1]
		rest = rest[:len(rest)-1]
		*out = append(*out, &ast.LabeledStmt{
			Label: newID(labelForBlock(b)),
			Stmt:  &ast.EmptyStmt{Implicit: true},
		})
		if err := em.emitBlockInto(b, out, &rest, ec); err != nil {
			return err
		}
	}
	return nil
}

// gotoBlock returns the goto to b.
func gotoBlock(b *ssa.Block) ast.Stmt {
	return &ast.BranchStmt{Tok: token.GOTO, Label: newID(labelForBlock(b))}
}

// edge returns the statements of the edge e from pred, before the goto: the
// checks it carries into a loop (memLoopEntryGuards) and the copies to the phis.
func (em *ssaEmitter) edge(ec *emitCtx, pred *ssa.Block, e ssa.Edge) ([]ast.Stmt, error) {
	guards, err := em.memLoopEntryGuards(pred, e.Block, e.Index, ec.emitExpr)
	if err != nil {
		return nil, err
	}
	tmp := &ast.BlockStmt{List: guards}
	err = em.emitPhiAssignsFor(tmp, pred, e.Block, e.Index, ec.emitExpr, ec.stagedPhi)
	return tmp.List, err
}

// retStmt returns the return statement of blk, a BlockRet.
func (em *ssaEmitter) retStmt(blk *ssa.Block, ec *emitCtx) (ast.Stmt, error) {
	nRes := len(ec.f.Sig.Results)
	results := make([]ast.Expr, nRes)
	for i, rv := range blk.Values[len(blk.Values)-nRes:] {
		if rv.Op != ssa.OpCopy {
			return nil, fmt.Errorf("ssa emit: expected OpCopy at Ret tail, got %v", rv.Op)
		}
		e, err := ec.emitExpr(rv.Args[0])
		if err != nil {
			return nil, err
		}
		results[i] = em.untypedInt(rv.Args[0], e)
	}
	return &ast.ReturnStmt{Results: results}, nil
}

// emitBlockInto appends the values and the end of blk to out. It adds the
// blocks that blk immediately dominates and that are not in an arm to rest, of
// which the last one follows: that is the one blk goes to after an if or
// switch, and then come the merges. What the arms go to is written after
// everything else in the list, so that it does not part a block from the merge
// that it goes on to.
func (em *ssaEmitter) emitBlockInto(blk *ssa.Block, out *[]ast.Stmt, rest *[]*ssa.Block, ec *emitCtx) error {
	if mask, ok := em.spinHeaders[blk.ID]; ok {
		*out = append(*out, em.spinGuardStmts(mask)...)
	}
	*out = append(*out, em.stepsAtBlock(blk)...)
	vals, err := em.blockValueStmts(ec.f, blk, ec.hoist, ec.emitExpr)
	if err != nil {
		return err
	}
	*out = append(*out, vals...)
	end := func(stmts ...ast.Stmt) {
		em.markStmts(endValue(ec.f, blk), stmts...)
		*out = append(*out, stmts...)
	}
	arm := func(e ssa.Edge) ([]ast.Stmt, error) {
		stmts, err := em.edge(ec, blk, e)
		if err != nil {
			return nil, err
		}
		if ec.enteredOnce(e.Block) {
			if ec.inPlace(e.Block) {
				ec.depth++
				err = em.emitFrom(e.Block, &stmts, ec)
				ec.depth--
				return stmts, err
			}
			*rest = slices.Insert(*rest, 0, e.Block)
		}
		return append(stmts, gotoBlock(e.Block)), nil
	}
	var last ssa.Edge // the one that is not in an arm
	switch blk.Kind {
	case ssa.BlockPlain:
		if len(blk.Succs) != 1 {
			return fmt.Errorf("ssa emit: Plain block b%d has %d successors", blk.ID, len(blk.Succs))
		}
		last = blk.Succs[0]
	case ssa.BlockIf:
		if len(blk.Succs) != 2 || blk.Control == nil {
			return fmt.Errorf("ssa emit: malformed If block b%d", blk.ID)
		}
		condExpr, err := em.emitBoolCond(blk.Control, ec.emitExpr)
		if err != nil {
			return err
		}
		then, err := arm(blk.Succs[0])
		if err != nil {
			return err
		}
		end(&ast.IfStmt{Cond: condExpr, Body: &ast.BlockStmt{List: then}})
		last = blk.Succs[1]
	case ssa.BlockBrTable:
		if blk.Control == nil || len(blk.Succs) == 0 || len(blk.TableCases) != len(blk.Succs) {
			return fmt.Errorf("ssa emit: malformed BrTable block b%d", blk.ID)
		}
		selExpr, err := ec.emitExpr(blk.Control)
		if err != nil {
			return err
		}
		swBody := &ast.BlockStmt{}
		for si, e := range blk.Succs {
			if si == blk.TableDefault {
				last = e
				continue
			}
			body, err := arm(e)
			if err != nil {
				return err
			}
			caseExprs := make([]ast.Expr, len(blk.TableCases[si]))
			for ci, cv := range blk.TableCases[si] {
				caseExprs[ci] = &ast.BasicLit{Kind: token.INT, Value: fmt.Sprintf("%d", cv)}
			}
			swBody.List = append(swBody.List, &ast.CaseClause{List: caseExprs, Body: body})
		}
		end(&ast.SwitchStmt{Tag: selExpr, Body: swBody})
	case ssa.BlockRet:
		s, err := em.retStmt(blk, ec)
		if err != nil {
			return err
		}
		end(append(em.stepsStore(), s)...)
		return nil
	case ssa.BlockUnreachable:
		end(em.trapStmts(blk)...)
		return nil
	case ssa.BlockThrow:
		ts, err := em.throwStmt(blk, ec.emitExpr)
		if err != nil {
			return err
		}
		end(append(em.stepsStore(), ts)...)
		return nil
	default:
		return fmt.Errorf("ssa emit: unknown block kind %v on b%d", blk.Kind, blk.ID)
	}
	stmts, err := em.edge(ec, blk, last)
	if err != nil {
		return err
	}
	*out = append(*out, stmts...)
	*rest = append(*rest, ec.merges[blk.ID]...)
	if ec.enteredOnce(last.Block) {
		*rest = append(*rest, last.Block)
	} else {
		*out = append(*out, gotoBlock(last.Block))
	}
	return nil
}

// blockValueStmts returns the statements that compute the values of blk, a
// block of f: an assignment to each hoisted value and a statement for each
// other value with a side effect. Phis are assigned on the edges, projections
// with their tuple, and the results of a return are part of its statement.
func (em *ssaEmitter) blockValueStmts(f *ssa.Func, blk *ssa.Block, hoist map[ssa.ValueID]bool, emit func(*ssa.Value) (ast.Expr, error)) ([]ast.Stmt, error) {
	end := len(blk.Values)
	if blk.Kind == ssa.BlockRet {
		end = max(end-len(f.Sig.Results), 0)
	}
	var out []ast.Stmt
	for _, v := range blk.Values[:end] {
		if v.Op == ssa.OpPhi || v.Op == ssa.OpSelect {
			continue
		}
		begin := len(out)
		pre, err := em.valuePrelude(v, emit)
		if err != nil {
			return nil, err
		}
		out = append(out, pre...)
		out = append(out, em.stepsBeforeCall(v)...)
		if stmt, err := em.emitInPlace(v, emit); err != nil {
			return nil, err
		} else if stmt != nil {
			out = append(out, stmt)
		} else if hoist[v.ID] {
			rhs, err := em.emitOp(v, emit)
			if err != nil {
				return nil, err
			}
			out = append(out, assign(newID(varNameForValue(v)), em.untypedInt(v, rhs)))
		} else if v.HasSideEffect() {
			stmt, err := em.emitSideEffectStmt(v, emit)
			if err != nil {
				return nil, err
			}
			out = append(out, stmt)
		}
		out = em.maybeMemBaseRefresh(out, v)
		out = em.stepsAfterCall(out, v)
		if out, err = em.stepsAfterBulk(out, v, emit); err != nil {
			return nil, err
		}
		em.markStmts(v, out[begin:]...)
	}
	return out, nil
}

// emitPhiAssignsFor appends, at the end of predecessor block `pred`,
// the assignments that move each phi in `succ` to its incoming value
// along the pred→succ edge. predIdx is the position of that edge in
// succ.Preds.
//
// CRITICAL — parallel-copy semantics. SSA phis at a join all take
// effect simultaneously on the edge. A naive sequential lowering
//
//	v5 = v5 + 1      // phi for i
//	v6 = v6 + v5     // phi for acc — wrongly sees the *new* v5
//
// computes acc using the post-increment i. The fix is needed ONLY when
// such a hazard is present. emitMultiBlock pre-computes stagedPhi: the
// phis that genuinely need it. For those, every RHS is evaluated into a
// `__phiN` temp first and the phi vars assigned from the temps. Phis
// not in stagedPhi (the common if/else merge) get a plain, direct
// `vN = rhs` copy — so the emitted Go mirrors the SSA without noise.
func (em *ssaEmitter) emitPhiAssignsFor(dst *ast.BlockStmt, pred, succ *ssa.Block, predIdx int, emitExpr func(*ssa.Value) (ast.Expr, error), stagedPhi map[ssa.ValueID]bool) error {
	type copyPair struct {
		phi    *ssa.Value
		src    *ssa.Value
		rhs    ast.Expr
		staged bool
	}
	var copies []copyPair
	for _, v := range succ.Values {
		if v.Op != ssa.OpPhi {
			continue
		}
		if predIdx >= len(v.Args) {
			return fmt.Errorf("ssa emit: phi v%d has %d args, pred index %d", v.ID, len(v.Args), predIdx)
		}
		src := v.Args[predIdx]
		// Skip the trivial self-copy `phi = phi` (a loop-invariant
		// local whose back-edge value is the phi itself).
		if src == v {
			continue
		}
		rhs, err := emitExpr(src)
		if err != nil {
			return err
		}
		// The phi variable and its staging temp are declared with the
		// phi's type, which is src's.
		copies = append(copies, copyPair{phi: v, src: src, rhs: em.untypedInt(src, rhs), staged: stagedPhi[v.ID]})
	}
	if len(copies) == 0 {
		return nil
	}
	// Staged phis: RHS → temp first (captures pre-edge values).
	for _, c := range copies {
		if !c.staged {
			continue
		}
		dst.List = append(dst.List, &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{newID(phiTempName(c.phi))},
			Rhs: []ast.Expr{c.rhs},
		})
		em.markStmts(c.src, dst.List[len(dst.List)-1])
	}
	// Assign each phi var: from its temp (staged) or directly (not).
	for _, c := range copies {
		rhs := c.rhs
		if c.staged {
			rhs = newID(phiTempName(c.phi))
		}
		dst.List = append(dst.List, &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{newID(varNameForValue(c.phi))},
			Rhs: []ast.Expr{rhs},
		})
		em.markStmts(c.src, dst.List[len(dst.List)-1])
	}
	return nil
}

// phiTempName is the staging-temp identifier for a phi's edge copy.
func phiTempName(phi *ssa.Value) string { return fmt.Sprintf("__phi%d", phi.ID) }

// emitBoolCond turns a TypeBool SSA value into a Go boolean expression.
// Bool values are produced only by comparison ops; if v is a comparison
// we inline its operator on the operands.
func (em *ssaEmitter) emitBoolCond(v *ssa.Value, emitExpr func(*ssa.Value) (ast.Expr, error)) (ast.Expr, error) {
	if emit.ComparesInts(v.Op) {
		lhs, err := emitExpr(v.Args[0])
		if err != nil {
			return nil, err
		}
		rhs, err := emitExpr(v.Args[1])
		if err != nil {
			return nil, err
		}
		tok, _, ok := binarySSAOp(v.Op)
		if !ok {
			return nil, fmt.Errorf("emitBoolCond: no token for %v", v.Op)
		}
		switch v.Op {
		case ssa.OpLtU32, ssa.OpLeU32, ssa.OpLtU64, ssa.OpLeU64:
			return em.unsignedCompare(v.Args[0], v.Args[1], lhs, rhs, tok), nil
		}
		lhs, rhs = em.untypedOperands(v.Args[0], v.Args[1], lhs, rhs)
		return &ast.BinaryExpr{X: lhs, Op: tok, Y: rhs}, nil
	}
	if v.Op == ssa.OpRefIsNull {
		ref, err := emitExpr(v.Args[0])
		if err != nil {
			return nil, err
		}
		return &ast.BinaryExpr{X: ref, Op: token.EQL, Y: newID("nil")}, nil
	}
	// Fallback: compare value's i32 form to 0.
	expr, err := emitExpr(v)
	if err != nil {
		return nil, err
	}
	return &ast.BinaryExpr{X: expr, Op: token.NEQ, Y: intLit(0)}, nil
}

// sortedValueIDs returns the keys of m in ascending order.
func sortedValueIDs(m map[ssa.ValueID]bool) []ssa.ValueID {
	out := make([]ssa.ValueID, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func varNameForValue(v *ssa.Value) string { return fmt.Sprintf("v%d", v.ID) }
func labelForBlock(b *ssa.Block) string   { return fmt.Sprintf("L%d", b.ID) }

// throwStmt renders a BlockThrow terminator as `panic(&wasmExc{Tag, Vals})`.
// The `panic` builtin is recognised by Go's termination analysis, so no
// trailing for{} is needed. The thrown operands are the block's last ThrowArgc
// OpCopy markers (mirroring BlockRet), widened to the wasmExc uint64 slots.
func (em *ssaEmitter) throwStmt(blk *ssa.Block, emitExpr func(*ssa.Value) (ast.Expr, error)) (ast.Stmt, error) {
	if em.t != nil {
		em.t.usesWasmExc = true
	}
	// rethrow: re-raise the exception caught by the handler the rethrow's
	// label resolved to. panic(<caught exc>) — no fresh wasmExc is built.
	// RethrowRegion picks the right exception when handlers nest (`rethrow 1`
	// inside an inner catch re-raises the OUTER try's exception); a nil
	// region falls back to the lexically-current handler variable.
	if blk.IsRethrow {
		excVar := ""
		if blk.RethrowRegion != nil {
			excVar = em.excVarOfRegion[blk.RethrowRegion]
		}
		if excVar == "" {
			excVar = em.catchExcVar
		}
		if excVar == "" {
			return nil, fmt.Errorf("ssa emit: rethrow outside a catch handler")
		}
		return &ast.ExprStmt{X: &ast.CallExpr{Fun: newID("panic"), Args: []ast.Expr{newID(excVar)}}}, nil
	}
	n := blk.ThrowArgc
	if len(blk.Values) < n {
		return nil, fmt.Errorf("ssa emit: Throw block has %d values, need %d operands", len(blk.Values), n)
	}
	ops := blk.Values[len(blk.Values)-n:]
	vals := make([]ast.Expr, 0, n)
	for _, o := range ops {
		if o.Op != ssa.OpCopy {
			return nil, fmt.Errorf("ssa emit: expected OpCopy at Throw tail, got %v", o.Op)
		}
		e, err := emitExpr(o.Args[0])
		if err != nil {
			return nil, err
		}
		vals = append(vals, em.widenToExcSlot(o.Args[0], e))
	}
	lit := &ast.UnaryExpr{Op: token.AND, X: &ast.CompositeLit{
		Type: em.wasmExcType(),
		Elts: []ast.Expr{
			&ast.KeyValueExpr{Key: newID("Tag"), Value: &ast.BasicLit{Kind: token.INT, Value: fmt.Sprint(blk.TagIndex)}},
			&ast.KeyValueExpr{Key: newID("Vals"), Value: &ast.CompositeLit{
				Type: &ast.ArrayType{Elt: newID("uint64")},
				Elts: vals,
			}},
		},
	}}
	return &ast.ExprStmt{X: &ast.CallExpr{Fun: newID("panic"), Args: []ast.Expr{lit}}}, nil
}

// narrowExcSlot converts a wasmExc uint64 operand slot back to its wasm type.
func (em *ssaEmitter) narrowExcSlot(slot ast.Expr, t ssa.Type) ast.Expr {
	call := func(fn string, arg ast.Expr) ast.Expr {
		return &ast.CallExpr{Fun: newID(fn), Args: []ast.Expr{arg}}
	}
	switch t {
	case ssa.TypeI64:
		return call("int64", slot)
	case ssa.TypeF32:
		if em.t != nil {
			em.t.use("math")
		}
		return &ast.CallExpr{
			Fun:  &ast.SelectorExpr{X: newID("math"), Sel: newID("Float32frombits")},
			Args: []ast.Expr{call("uint32", slot)},
		}
	case ssa.TypeF64:
		if em.t != nil {
			em.t.use("math")
		}
		// The uint64 conversion is required, not cosmetic: OpCatchArg
		// narrows the dispatch's int64-typed snapshot, and
		// Float64frombits does not accept int64.
		return &ast.CallExpr{
			Fun:  &ast.SelectorExpr{X: newID("math"), Sel: newID("Float64frombits")},
			Args: []ast.Expr{call("uint64", slot)},
		}
	default: // i32 / bool
		return call("int32", slot)
	}
}

// widenToExcSlot converts expr, the expression emitted for v, to the uint64
// operand slot used by wasmExc (the inverse of narrowExcSlot).
func (em *ssaEmitter) widenToExcSlot(v *ssa.Value, expr ast.Expr) ast.Expr {
	if c, bits, ok := inlineIntConst(v, expr); ok {
		if bits == 32 {
			c = int64(uint32(c))
		}
		return uintLit(uint64(c)) // Go converts no negative constant to it
	}
	u64 := func(arg ast.Expr) ast.Expr {
		return &ast.CallExpr{Fun: newID("uint64"), Args: []ast.Expr{arg}}
	}
	switch v.Type {
	case ssa.TypeI64:
		return u64(expr)
	case ssa.TypeF32:
		if em.t != nil {
			em.t.use("math")
		}
		return u64(&ast.CallExpr{Fun: newID("uint32"), Args: []ast.Expr{
			&ast.CallExpr{Fun: &ast.SelectorExpr{X: newID("math"), Sel: newID("Float32bits")}, Args: []ast.Expr{expr}},
		}})
	case ssa.TypeF64:
		if em.t != nil {
			em.t.use("math")
		}
		return &ast.CallExpr{Fun: &ast.SelectorExpr{X: newID("math"), Sel: newID("Float64bits")}, Args: []ast.Expr{expr}}
	default: // i32 / bool: zero-extend the 32-bit value
		return u64(&ast.CallExpr{Fun: newID("uint32"), Args: []ast.Expr{expr}})
	}
}

func goTypeForSSAType(t ssa.Type) ast.Expr {
	switch t {
	case ssa.TypeI32:
		return newID("int32")
	case ssa.TypeI64:
		return newID("int64")
	case ssa.TypeF32:
		return newID("float32")
	case ssa.TypeF64:
		return newID("float64")
	case ssa.TypeBool:
		// Bool values are stored as i32(0/1) when hoisted (matches
		// wasm comparison result semantics).
		return newID("int32")
	case ssa.TypeV128:
		// v128 lanes, little-endian: [0] = lanes 0-7, [1] = lanes 8-15.
		return &ast.ArrayType{Len: intLit(2), Elt: newID("uint64")}
	case ssa.TypeRef:
		return newID("any")
	}
	return newID("int32")
}

// emitOp lowers a single SSA value to a Go expression. Pure values
// lower inline; OpCopy folds to its argument. Memory ops call the
// generated helper functions (mload32, mstore32, ...) and register
// them with the translator's helper set so they're emitted in the
// output file's helper section.
func (em *ssaEmitter) emitOp(v *ssa.Value, emit func(*ssa.Value) (ast.Expr, error)) (ast.Expr, error) {
	switch v.Op {
	case ssa.OpParam:
		return newID(fmt.Sprintf("l%d", v.AuxInt)), nil
	case ssa.OpConst32:
		return goConstI32(int32(v.AuxInt)), nil
	case ssa.OpHiddenConst32:
		return &ast.CallExpr{Fun: newID("int32"), Args: []ast.Expr{em.constsIndexExpr(uint64(uint32(v.AuxInt)))}}, nil
	case ssa.OpConst64:
		return goConstI64(v.AuxInt), nil
	case ssa.OpHiddenConst64:
		return &ast.CallExpr{Fun: newID("int64"), Args: []ast.Expr{em.constsIndexExpr(uint64(v.AuxInt))}}, nil
	case ssa.OpTrunc64To32:
		// wasm i32.wrap_i64 semantics: low 32 bits.
		a, err := emit(v.Args[0])
		if err != nil {
			return nil, err
		}
		return &ast.CallExpr{Fun: newID("int32"), Args: []ast.Expr{
			&ast.CallExpr{Fun: newID("uint32"), Args: []ast.Expr{
				&ast.CallExpr{Fun: newID("uint64"), Args: []ast.Expr{a}}}}}}, nil
	case ssa.OpExtend32To64U:
		a, err := emit(v.Args[0])
		if err != nil {
			return nil, err
		}
		return &ast.CallExpr{Fun: newID("int64"), Args: []ast.Expr{
			&ast.CallExpr{Fun: newID("uint32"), Args: []ast.Expr{a}}}}, nil
	case ssa.OpConstF32:
		f := math.Float32frombits(uint32(v.AuxInt))
		if floatNeedsBitsEmission(float64(f)) && em.t != nil {
			em.t.use("math")
		}
		return goConstF32(f), nil
	case ssa.OpConstF64:
		f := math.Float64frombits(uint64(v.AuxInt))
		if floatNeedsBitsEmission(f) && em.t != nil {
			em.t.use("math")
		}
		return goConstF64(f), nil
	case ssa.OpCopy:
		return emit(v.Args[0])
	case ssa.OpPhi:
		return newID(varNameForValue(v)), nil
	case ssa.OpLocalGet:
		// Mutable-locals mode: read the local variable `lN` (params and
		// declared locals share the same naming).
		return newID(fmt.Sprintf("l%d", v.AuxInt)), nil
	case ssa.OpCatchArg:
		// The i-th operand of the exception this handler caught: a copy of
		// the value the dispatch snapshotted, narrowed to the operand type.
		if len(v.Args) != 1 {
			return nil, fmt.Errorf("ssa emit: OpCatchArg without its saved slot")
		}
		slot, err := emit(v.Args[0])
		if err != nil {
			return nil, err
		}
		return em.narrowExcSlot(slot, v.Type), nil
	}
	switch v.Op {
	case ssa.OpRefNull:
		return &ast.CallExpr{Fun: newID("any"), Args: []ast.Expr{newID("nil")}}, nil
	case ssa.OpRefFunc:
		return &ast.CallExpr{Fun: newID("any"), Args: []ast.Expr{em.t.funcRef(uint32(v.AuxInt))}}, nil
	case ssa.OpRefIsNull:
		cond, err := em.emitBoolCond(v, emit)
		if err != nil {
			return nil, err
		}
		return em.boolToI32(cond), nil
	case ssa.OpTableGet, ssa.OpTableSize, ssa.OpTableGrow:
		return em.emitTableOp(v, emit)
	case ssa.OpGlobalGet:
		idx := uint32(v.AuxInt)
		if em.t.isOthersFuncref(idx) {
			return em.t.enter(em.t.globalRef(idx), wasm.ValFuncref), nil
		}
		return em.t.globalRef(idx), nil
	case ssa.OpCallDirect:
		return em.emitCallDirect(v, emit)
	case ssa.OpCallImport:
		return em.emitCallImport(v, emit)
	case ssa.OpCallIndirect:
		return em.emitCallIndirect(v, emit)
	case ssa.OpHelperCall:
		return em.emitHelperCall(v, emit)
	case ssa.OpAtomicCall, ssa.OpTagCall:
		// Module-aware helper: helper(m, args...). The helpers live with
		// memoryCopy et al and go through useHelper/helperRef, but those of
		// OpTagCall are in linkedtags.go.txt.
		name, ok := v.Aux.(string)
		if !ok || name == "" {
			return nil, fmt.Errorf("ssa emit: %s without name aux", v.Op)
		}
		// Full-width loads/stores and every read-modify-write skip the
		// helper chain and are emitted in line; see emit_memops.go.
		if expr, done, err := em.emitAtomicInline(v, emit); err != nil {
			return nil, err
		} else if done {
			return expr, nil
		}
		if v.Op == ssa.OpAtomicCall {
			em.useHelper(name)
		}
		args := []ast.Expr{newID("m")}
		for _, a := range v.Args {
			e, err := emit(a)
			if err != nil {
				return nil, err
			}
			args = append(args, e)
		}
		return &ast.CallExpr{Fun: em.helperRef(name), Args: args}, nil
	case ssa.OpExcPending:
		return em.fieldRef("excPending"), nil
	case ssa.OpExcTag:
		return &ast.CallExpr{Fun: newID("int32"), Args: []ast.Expr{em.fieldRef("excTag")}}, nil
	case ssa.OpExcVal:
		slot := &ast.IndexExpr{X: em.fieldRef("excVals"), Index: intLit(v.AuxInt)}
		return em.narrowExcSlot(slot, v.Type), nil
	case ssa.OpSimdConst:
		lanes, ok := v.Aux.([2]uint64)
		if !ok {
			return nil, fmt.Errorf("ssa emit: OpSimdConst without [2]uint64 aux")
		}
		lit := &ast.CompositeLit{
			Type: &ast.ArrayType{Len: intLit(2), Elt: newID("uint64")},
			Elts: []ast.Expr{
				&ast.BasicLit{Kind: token.INT, Value: fmt.Sprintf("0x%x", lanes[0])},
				&ast.BasicLit{Kind: token.INT, Value: fmt.Sprintf("0x%x", lanes[1])},
			},
		}
		em.markSimdConst(lit)
		return lit, nil
	case ssa.OpSimdCall:
		// Pure SIMD helper: helper(args...).
		name, ok := v.Aux.(string)
		if !ok || name == "" {
			return nil, fmt.Errorf("ssa emit: OpSimdCall without name aux")
		}
		em.useHelper(name)
		var args []ast.Expr
		for _, a := range v.Args {
			e, err := emit(a)
			if err != nil {
				return nil, err
			}
			args = append(args, e)
		}
		call := &ast.CallExpr{Fun: em.helperRef(name), Args: args}
		em.markSimdCall(call, name, v, 0)
		return call, nil
	case ssa.OpSimdMemCall:
		// Module-aware SIMD memory helper: helper(m, args...).
		name, ok := v.Aux.(string)
		if !ok || name == "" {
			return nil, fmt.Errorf("ssa emit: OpSimdMemCall without name aux")
		}
		em.useHelper(name)
		args := []ast.Expr{newID("m")}
		for _, a := range v.Args {
			e, err := emit(a)
			if err != nil {
				return nil, err
			}
			args = append(args, e)
		}
		call := &ast.CallExpr{Fun: em.helperRef(name), Args: args}
		em.markSimdCall(call, name, v, 1)
		return call, nil
	case ssa.OpMemSize:
		name := "memorySize"
		if em.mem64 {
			name = "memorySize64"
		}
		em.useHelper(name)
		return &ast.CallExpr{Fun: em.helperRef(name), Args: []ast.Expr{newID("m")}}, nil
	case ssa.OpMemGrow:
		name := "memoryGrow"
		if em.mem64 {
			name = "memoryGrow64"
		}
		em.useHelper(name)
		delta, err := emit(v.Args[0])
		if err != nil {
			return nil, err
		}
		fun := em.helperRef(name)
		if em.t != nil {
			fun = em.t.memoryGrowRef()
		}
		return &ast.CallExpr{Fun: fun, Args: []ast.Expr{newID("m"), delta}}, nil
	}
	// Inline memory loads: emit the unsafe deref expression directly
	// rather than calling a helper. See emit_memops.go for the per-
	// function PC-budget rationale. Both structured and goto-form
	// paths reach here through emitOp, so the inline form is uniform
	// across the whole transpiler output.
	if _, ok := loadSpec(v); ok {
		return em.emitMemLoadExpr(v, emit)
	}
	if tok, mode, ok := binarySSAOp(v.Op); ok {
		lhs, err := emit(v.Args[0])
		if err != nil {
			return nil, err
		}
		rhs, err := emit(v.Args[1])
		if err != nil {
			return nil, err
		}
		if mode&(1<<4) != 0 { // unsigned compare
			return em.boolToI32(em.unsignedCompare(v.Args[0], v.Args[1], lhs, rhs, tok)), nil
		}
		if v.Op == ssa.OpShrU32 || v.Op == ssa.OpShrU64 {
			return em.emitShrU(lhs, rhs, v), nil
		}
		return em.wrapBinary(mode, lhs, rhs, tok, v), nil
	}
	return nil, fmt.Errorf("ssa emit: unsupported op %v", v.Op)
}

// tupleVars returns the variables of the results of call, which has several:
// those of its projections, which are in its block, and _ for a result
// nothing reads.
func (em *ssaEmitter) tupleVars(call *ssa.Value) []ast.Expr {
	var ft wasm.FuncType
	if call.Op == ssa.OpCallIndirect {
		_, typeIdx := call.Indexes()
		ft = em.t.mod.Types[typeIdx]
	} else {
		ft = em.t.mod.FuncTypeOf(uint32(call.AuxInt))
	}
	vars := make([]ast.Expr, len(ft.Results))
	for i := range vars {
		vars[i] = newID("_")
	}
	for _, v := range call.Block.Values {
		if v.Op == ssa.OpSelect && v.Args[0] == call {
			vars[v.AuxInt] = newID(varNameForValue(v))
		}
	}
	return vars
}

// emitSideEffectStmt dispatches a side-effecting SSA value to its
// statement form: inline memory store, global assignment, or call
// statement.
func (em *ssaEmitter) emitSideEffectStmt(v *ssa.Value, emit func(*ssa.Value) (ast.Expr, error)) (ast.Stmt, error) {
	if _, ok := storeSpec(v); ok {
		// Inline store, one-liner: `*(*T)(unsafe.Add(...)) = T(vN)`.
		// emit.ComputeHoist guarantees narrowing-store values are hoisted
		// so the cast is always runtime-safe. See emit_memops.go.
		return em.emitMemStoreStmt(v, emit)
	}
	switch v.Op {
	case ssa.OpLocalSet:
		// Mutable-locals mode: assign the local variable `lN = <value>`.
		rhs, err := emit(v.Args[0])
		if err != nil {
			return nil, err
		}
		return &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{newID(fmt.Sprintf("l%d", v.AuxInt))},
			Rhs: []ast.Expr{em.untypedInt(v.Args[0], rhs)},
		}, nil
	case ssa.OpGlobalSet:
		return em.emitGlobalSetStmt(v, emit)
	case ssa.OpTableSet:
		idx, err := emit(v.Args[0])
		if err != nil {
			return nil, err
		}
		ref, err := emit(v.Args[1])
		if err != nil {
			return nil, err
		}
		table := uint32(v.AuxInt)
		elem := em.tableElem(table, v.Args[0], idx)
		return &ast.AssignStmt{Tok: token.ASSIGN, Lhs: []ast.Expr{elem}, Rhs: []ast.Expr{em.t.toTable(table, ref)}}, nil
	case ssa.OpElemDrop:
		return &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{em.t.passiveElementsRef(uint32(v.AuxInt))},
			Rhs: []ast.Expr{newID("nil")},
		}, nil
	case ssa.OpTableFill, ssa.OpTableCopy, ssa.OpTableInit:
		call, err := em.emitTableOp(v, emit)
		if err != nil {
			return nil, err
		}
		return &ast.ExprStmt{X: call}, nil
	case ssa.OpCallDirect, ssa.OpCallImport, ssa.OpCallIndirect:
		expr, err := em.emitOp(v, emit)
		if err != nil {
			return nil, err
		}
		if v.Type != ssa.TypeTuple {
			return &ast.ExprStmt{X: expr}, nil
		}
		vars := em.tupleVars(v)
		stmts := []ast.Stmt{&ast.AssignStmt{Tok: token.ASSIGN, Lhs: vars, Rhs: []ast.Expr{expr}}}
		if v.Op == ssa.OpCallImport {
			for i, typ := range em.t.mod.FuncTypeOf(uint32(v.AuxInt)).Results {
				if name := vars[i].(*ast.Ident).Name; typ == wasm.ValFuncref && name != "_" {
					stmts = append(stmts, &ast.AssignStmt{Tok: token.ASSIGN, Lhs: []ast.Expr{newID(name)}, Rhs: []ast.Expr{em.t.enter(newID(name), typ)}})
				}
			}
		}
		if len(stmts) > 1 {
			return &ast.BlockStmt{List: stmts}, nil
		}
		return stmts[0], nil
	case ssa.OpTailCall:
		var args []ast.Expr
		for _, a := range v.Args {
			arg, err := emit(a)
			if err != nil {
				return nil, err
			}
			args = append(args, arg)
		}
		return &ast.BlockStmt{List: em.recordTailCall(uint32(v.AuxInt), v.Args, args)}, nil
	case ssa.OpUnreachable:
		return em.unreachable(), nil
	case ssa.OpMemGrow:
		// memory.grow value typically discarded; still emit as expr stmt.
		expr, err := em.emitOp(v, emit)
		if err != nil {
			return nil, err
		}
		return &ast.ExprStmt{X: expr}, nil
	case ssa.OpMemoryCopy:
		helperName := "memoryCopy"
		if em.mem64 {
			helperName = "memoryCopy64"
		}
		em.useHelper(helperName)
		dst, err := emit(v.Args[0])
		if err != nil {
			return nil, err
		}
		src, err := emit(v.Args[1])
		if err != nil {
			return nil, err
		}
		n, err := emit(v.Args[2])
		if err != nil {
			return nil, err
		}
		return &ast.ExprStmt{X: &ast.CallExpr{
			Fun:  em.helperRef(helperName),
			Args: []ast.Expr{newID("m"), dst, src, n},
		}}, nil
	case ssa.OpMemoryFill:
		helperName := "memoryFill"
		if em.mem64 {
			helperName = "memoryFill64"
		}
		em.useHelper(helperName)
		dst, err := emit(v.Args[0])
		if err != nil {
			return nil, err
		}
		val, err := emit(v.Args[1])
		if err != nil {
			return nil, err
		}
		n, err := emit(v.Args[2])
		if err != nil {
			return nil, err
		}
		return &ast.ExprStmt{X: &ast.CallExpr{
			Fun:  em.helperRef(helperName),
			Args: []ast.Expr{newID("m"), dst, val, n},
		}}, nil
	case ssa.OpMemoryInit:
		dst, err := emit(v.Args[0])
		if err != nil {
			return nil, err
		}
		src, err := emit(v.Args[1])
		if err != nil {
			return nil, err
		}
		n, err := emit(v.Args[2])
		if err != nil {
			return nil, err
		}
		call := func(helper string, args ...ast.Expr) ast.Stmt {
			em.useHelper(helper)
			return &ast.ExprStmt{X: &ast.CallExpr{Fun: em.helperRef(helper), Args: args}}
		}
		if em.t.hasPassiveData() {
			return call(em.t.memoryInit(), newID("m"), intLit(v.AuxInt), dst, src, n), nil
		}
		// The segment is an active one, which the constructor has dropped:
		// there is nothing in it to copy, and dst must be in the memory.
		fill := "memoryFill"
		if em.mem64 {
			fill = "memoryFill64"
		}
		return &ast.BlockStmt{List: []ast.Stmt{
			&ast.IfStmt{
				Cond: &ast.BinaryExpr{X: &ast.BinaryExpr{X: src, Op: token.OR, Y: n}, Op: token.NEQ, Y: intLit(0)},
				Body: &ast.BlockStmt{List: []ast.Stmt{call("wasm_trap_meminit_oob")}},
			},
			call(fill, newID("m"), dst, intLit(0), intLit(0)),
		}}, nil
	case ssa.OpExcRaise:
		// Store tag and operands, then set the flag. The block branches to
		// a handler or to a propagating return right after.
		if len(v.Args) == 0 {
			return nil, fmt.Errorf("ssa emit: OpExcRaise without a tag arg")
		}
		tagExpr, err := emit(v.Args[0])
		if err != nil {
			return nil, err
		}
		stmts := []ast.Stmt{&ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{em.fieldRef("excTag")},
			Rhs: []ast.Expr{&ast.CallExpr{Fun: newID("uint32"), Args: []ast.Expr{tagExpr}}},
		}}
		for i, a := range v.Args[1:] {
			e, err := emit(a)
			if err != nil {
				return nil, err
			}
			stmts = append(stmts, &ast.AssignStmt{
				Tok: token.ASSIGN,
				Lhs: []ast.Expr{&ast.IndexExpr{X: em.fieldRef("excVals"), Index: intLit(int64(i))}},
				Rhs: []ast.Expr{em.widenToExcSlot(a, e)},
			})
		}
		stmts = append(stmts, &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{em.fieldRef("excPending")},
			Rhs: []ast.Expr{intLit(1)},
		})
		return &ast.BlockStmt{List: stmts}, nil
	case ssa.OpExcRearm:
		return &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{em.fieldRef("excPending")},
			Rhs: []ast.Expr{intLit(1)},
		}, nil
	case ssa.OpExcClear:
		return &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{em.fieldRef("excPending")},
			Rhs: []ast.Expr{intLit(0)},
		}, nil
	case ssa.OpDataDrop:
		em.useHelper("dataDrop")
		return &ast.ExprStmt{X: &ast.CallExpr{
			Fun:  em.helperRef("dataDrop"),
			Args: []ast.Expr{newID("m"), intLit(v.AuxInt)},
		}}, nil
	}
	expr, err := em.emitOp(v, emit)
	if err != nil {
		return nil, err
	}
	return &ast.ExprStmt{X: expr}, nil
}

// emitGlobalSetStmt handles OpGlobalSet as a statement (assigns to the
// global's globalRef).
func (em *ssaEmitter) emitGlobalSetStmt(v *ssa.Value, emit func(*ssa.Value) (ast.Expr, error)) (ast.Stmt, error) {
	val, err := emit(v.Args[0])
	if err != nil {
		return nil, err
	}
	val, idx := em.untypedInt(v.Args[0], val), uint32(v.AuxInt)
	if em.t.isOthersFuncref(idx) {
		val = em.t.leave(val, wasm.ValFuncref)
	}
	return &ast.AssignStmt{Tok: token.ASSIGN, Lhs: []ast.Expr{em.t.globalRef(idx)}, Rhs: []ast.Expr{val}}, nil
}

// fieldRef returns the AST expression `m.<field>` honoring single- vs
// multi-package field capitalisation.
func (em *ssaEmitter) fieldRef(field string) ast.Expr {
	if em.t != nil {
		return em.t.fieldRef(field)
	}
	return &ast.SelectorExpr{X: newID("m"), Sel: newID(field)}
}

// emitCallDirect produces a call expression `Fn<N>(m, args...)` for a
// direct call to a defined wasm function.
func (em *ssaEmitter) emitCallDirect(v *ssa.Value, emit func(*ssa.Value) (ast.Expr, error)) (ast.Expr, error) {
	args := []ast.Expr{newID("m")}
	for _, a := range v.Args {
		ae, err := emit(a)
		if err != nil {
			return nil, err
		}
		// A translated function's parameter has its wasm type's Go type.
		args = append(args, em.untypedInt(a, ae))
	}
	var fun ast.Expr
	if em.t != nil {
		fun = em.t.funcRef(uint32(v.AuxInt))
	} else {
		fun = newID(fmt.Sprintf("Fn%d", v.AuxInt))
	}
	return &ast.CallExpr{Fun: fun, Args: args}, nil
}

// valuePrelude returns the statements a value's emission must be
// preceded by: a memory64 access's bounds check (see memAccessGuard),
// and an inline atomic's test of the alignment (see
// atomicAlignmentGuard).
func (em *ssaEmitter) valuePrelude(v *ssa.Value, emit func(*ssa.Value) (ast.Expr, error)) ([]ast.Stmt, error) {
	guard, err := em.memAccessGuard(v, emit)
	if err != nil {
		return nil, err
	}
	alignment, err := em.atomicAlignmentGuard(v, emit)
	return append(guard, alignment...), err
}

// emitCallImport produces `m.<modField>.<MethodName>(m, args...)` for
// a wasm import call.
func (em *ssaEmitter) emitCallImport(v *ssa.Value, emit func(*ssa.Value) (ast.Expr, error)) (ast.Expr, error) {
	if em.t == nil {
		return nil, fmt.Errorf("ssa emit: CallImport needs translator binding")
	}
	// AuxInt is the callee's function index, which counts the function
	// imports only.
	imp, ok := em.t.mod.FuncImport(uint32(v.AuxInt))
	if !ok {
		return nil, fmt.Errorf("ssa emit: CallImport v%d: function %d is not an imported function", v.ID, v.AuxInt)
	}
	ft := em.t.mod.Types[imp.TypeIdx]
	args := []ast.Expr{newID("m")}
	for i, a := range v.Args {
		ae, err := emit(a)
		if err != nil {
			return nil, err
		}
		args = append(args, em.t.leave(ae, ft.Params[i]))
	}
	call := em.t.importCall(imp, args)
	if len(ft.Results) == 1 { // else see emitSideEffectStmt
		call = em.t.enter(call, ft.Results[0])
	}
	return call, nil
}

// emitCallIndirect produces a call via table dispatch:
//
//	table[idx].(func(*Module, args...) ret)(m, args...)
func (em *ssaEmitter) emitCallIndirect(v *ssa.Value, emit func(*ssa.Value) (ast.Expr, error)) (ast.Expr, error) {
	if em.t == nil {
		return nil, fmt.Errorf("ssa emit: CallIndirect needs translator binding")
	}
	// args[0] = table index, args[1..] = call params
	tableIdx, err := emit(v.Args[0])
	if err != nil {
		return nil, err
	}
	table, typeIdx := v.Indexes()
	callee := em.t.callee(table, em.tableElem(table, v.Args[0], tableIdx), typeIdx)
	args := []ast.Expr{newID("m")}
	for _, a := range v.Args[1:] {
		ae, err := emit(a)
		if err != nil {
			return nil, err
		}
		args = append(args, em.untypedInt(a, ae))
	}
	return &ast.CallExpr{Fun: callee, Args: args}, nil
}

// useHelper registers a helper name with the translator (if bound) so
// the helper's source is included in the output's helpers section.
// nil translator (unit tests) silently no-ops.
func (em *ssaEmitter) useHelper(name string) {
	if em.t == nil {
		return
	}
	em.t.useHelper(name)
}

// useImport registers a Go import package with the translator (if
// bound). nil translator (unit tests) silently no-ops.
func (em *ssaEmitter) useImport(pkg string) {
	if em.t == nil {
		return
	}
	em.t.use(pkg)
}

// helperRef returns the AST expression naming the helper, qualified for
// multi-package mode (base.Mload32) or bare for single-package mode.
// Falls back to bare identifier when translator is nil (tests).
func (em *ssaEmitter) helperRef(name string) ast.Expr {
	if em.t == nil {
		return newID(name)
	}
	return em.t.helperRef(name)
}

// wasmExcType returns the type-name expression for the wasmExc exception struct,
// qualified for the current package in multi-package mode (base.WasmExc).
func (em *ssaEmitter) wasmExcType() ast.Expr {
	if em.t == nil {
		return newID("wasmExc")
	}
	return em.t.wasmExcTypeExpr()
}

func goConstI32(n int32) ast.Expr {
	return &ast.CallExpr{
		Fun:  newID("int32"),
		Args: []ast.Expr{intLitSigned(int64(n))},
	}
}

func goConstI64(n int64) ast.Expr {
	return &ast.CallExpr{
		Fun:  newID("int64"),
		Args: []ast.Expr{intLitSigned(n)},
	}
}

// Untyped integer constants.
//
// goConstI32 / goConstI64 write an integer constant with its type,
// `int32(8)`, so that it means the same in every position. Most
// positions already give a constant that type, and there the emitter
// writes the bare constant, `8`: Go converts an untyped constant to
// the type its position requires, so the program and the code gc makes
// of it stay the same. The positions are chosen at emission from the
// SSA operands:
//
//   - untypedInt: a position whose type is the operand's own Go type
//     (int32 for i32, int64 for i64) and never an interface or a type
//     parameter: the assignment to a variable, field or memory cell
//     declared with that type, a function result, the argument of a
//     translated wasm function. The typed constant compiled there, so
//     the position has exactly its type.
//   - untypedOperands: one operand of an arithmetic or comparison
//     operator whose other operand is not constant. Go converts the
//     constant to the other operand's type, which is the same type.
//     When both are constant, both keep their type, so the expression
//     stays a typed constant expression.
//   - shiftCount: a constant shift count is written as the count wasm
//     uses, the value modulo the width.
//
// The left operand of a shift always keeps its type (an untyped one
// would give the shift with a constant count another type), and so
// does math.MinInt64, which intLitSigned writes as an expression.
// Functions with SIMD values keep every typed spelling: the
// scalarization and fusion passes (simd_scalarize.go, simd_fuse*.go)
// read constants, their width and the ui32/ui64 helpers from the AST.

// funcHasSimd reports whether f has a SIMD value, which makes
// emitFuncBody run the scalarization pass on its body.
func funcHasSimd(f *ssa.Func) bool {
	for _, blk := range f.Blocks {
		for _, v := range blk.Values {
			switch v.Op {
			case ssa.OpSimdConst, ssa.OpSimdCall, ssa.OpSimdMemCall:
				return true
			}
		}
	}
	return false
}

// inlineIntConst returns the value of v and its width in bits when e,
// the expression emitted for v, is an integer constant written in line
// by goConstI32 / goConstI64: v is an OpConst32 or OpConst64, possibly
// through copies, that was not hoisted into a variable (a hoisted value
// is emitted as its variable's name).
func inlineIntConst(v *ssa.Value, e ast.Expr) (c int64, bits int, ok bool) {
	if _, isVar := e.(*ast.Ident); isVar {
		return 0, 0, false
	}
	for v.Op == ssa.OpCopy && len(v.Args) == 1 {
		v = v.Args[0]
	}
	switch v.Op {
	case ssa.OpConst32:
		return int64(int32(v.AuxInt)), 32, true
	case ssa.OpConst64:
		return v.AuxInt, 64, true
	}
	return 0, 0, false
}

// untypedInt returns the bare constant for e, the expression emitted
// for v, when it is an integer constant written in line, and e
// otherwise. Callers use it only in positions whose type is v's own Go
// type (see "Untyped integer constants").
func (em *ssaEmitter) untypedInt(v *ssa.Value, e ast.Expr) ast.Expr {
	if !em.untypedInts {
		return e
	}
	c, _, ok := inlineIntConst(v, e)
	if !ok || c == math.MinInt64 {
		return e
	}
	return intLitSigned(c)
}

// untypedOperands applies untypedInt to the operands of a binary
// operator whose operands have one type, when exactly one of them is a
// constant written in line.
func (em *ssaEmitter) untypedOperands(x, y *ssa.Value, ex, ey ast.Expr) (ast.Expr, ast.Expr) {
	_, _, xConst := inlineIntConst(x, ex)
	_, _, yConst := inlineIntConst(y, ey)
	if xConst == yConst {
		return ex, ey
	}
	return em.untypedInt(x, ex), em.untypedInt(y, ey)
}

// shiftCount renders the count of a shift by e, the expression emitted
// for v, in a width-bit operation: `uint(e) % width`, as wasm takes the
// count modulo the width, or that count as a literal when e is a
// constant written in line. Beside SIMD values the fusion passes read
// the width from the `% width`, so there only a negative constant is
// replaced, as `uint(int32(-1))` does not compile: `uint(31) % 32`.
func (em *ssaEmitter) shiftCount(v *ssa.Value, e ast.Expr, width int64) ast.Expr {
	if c, _, ok := inlineIntConst(v, e); ok {
		count := uintLit(uint64(c) & uint64(width-1))
		if em.untypedInts {
			return count
		}
		if c < 0 {
			e = count
		}
	}
	return &ast.BinaryExpr{
		X:  &ast.CallExpr{Fun: newID("uint"), Args: []ast.Expr{e}},
		Op: token.REM,
		Y:  &ast.BasicLit{Kind: token.INT, Value: strconv.FormatInt(width, 10)},
	}
}

// unsignedInt converts e, the expression emitted for the i32 or i64
// value v, to uint32 or uint64. The conversion `uint32(e)` is the plain
// form, but when e is a constant expression it is a constant conversion,
// and one of a negative value does not compile (`uint32(int32(-1))`).
// The ui32 / ui64 helpers convert at run time whatever e is, since a
// call is never constant. So the plain conversion is used where e is
// never a constant expression (runtimeExpr), the helper elsewhere; both
// give the same bits.
func (em *ssaEmitter) unsignedInt(v *ssa.Value, e ast.Expr) ast.Expr {
	conv, helper := "uint32", "ui32"
	if v.Type == ssa.TypeI64 {
		conv, helper = "uint64", "ui64"
	}
	if em.untypedInts && runtimeExpr(v, e) {
		return &ast.CallExpr{Fun: newID(conv), Args: []ast.Expr{e}}
	}
	em.useHelper(helper)
	return &ast.CallExpr{Fun: em.helperRef(helper), Args: []ast.Expr{e}}
}

// unsignedCompare renders `x <tok> y` on the unsigned values of the
// i32 or i64 operands x and y, emitted as ex and ey. When exactly one
// of them is a constant written in line, that one is written as its
// unsigned value, untyped: the other side is a uint32 / uint64 that is
// not constant, so Go gives the constant that type.
func (em *ssaEmitter) unsignedCompare(x, y *ssa.Value, ex, ey ast.Expr, tok token.Token) ast.Expr {
	cx, xBits, xConst := inlineIntConst(x, ex)
	cy, yBits, yConst := inlineIntConst(y, ey)
	operand := func(v *ssa.Value, e ast.Expr, c int64, bits int, isConst bool) ast.Expr {
		if em.untypedInts && isConst && xConst != yConst {
			if bits == 32 {
				return uintLit(uint64(uint32(c)))
			}
			return uintLit(uint64(c))
		}
		return em.unsignedInt(v, e)
	}
	return &ast.BinaryExpr{
		X:  operand(x, ex, cx, xBits, xConst),
		Op: tok,
		Y:  operand(y, ey, cy, yBits, yConst),
	}
}

// runtimeExpr reports whether e, the expression emitted for the integer
// value v, is never a Go constant expression: e is a variable, or v's
// operation is emitted as a call, a memory or field read, or an
// operator applied to such a value. It errs on the side of false: the
// operands of an operator are judged by their operations, even those
// hoisted into variables.
func runtimeExpr(v *ssa.Value, e ast.Expr) bool {
	if _, isVar := e.(*ast.Ident); isVar {
		return true
	}
	return runtimeValue(v)
}

// runtimeValue is runtimeExpr judged on the SSA value alone. The walk
// through operators ends at the first operand that is not constant; as
// ConstProp folds the operators whose operands are all constant, it
// takes one path down the expression.
func runtimeValue(v *ssa.Value) bool {
	if _, ok := loadSpec(v); ok {
		return true
	}
	switch v.Op {
	case ssa.OpParam, ssa.OpPhi, ssa.OpLocalGet, ssa.OpGlobalGet,
		ssa.OpCallDirect, ssa.OpCallImport, ssa.OpCallIndirect,
		ssa.OpHelperCall, ssa.OpAtomicCall, ssa.OpTagCall, ssa.OpMemSize, ssa.OpMemGrow,
		// Comparisons are emitted as b2i32 calls, and the unsigned
		// right shift converts a constant operand with a helper call.
		ssa.OpEq32, ssa.OpEq64, ssa.OpNe32, ssa.OpNe64,
		ssa.OpLtS32, ssa.OpLtS64, ssa.OpLeS32, ssa.OpLeS64,
		ssa.OpLtU32, ssa.OpLtU64, ssa.OpLeU32, ssa.OpLeU64,
		ssa.OpShrU32, ssa.OpShrU64:
		return true
	case ssa.OpCopy, ssa.OpTrunc64To32, ssa.OpExtend32To64U,
		ssa.OpAdd32, ssa.OpAdd64, ssa.OpSub32, ssa.OpSub64,
		ssa.OpMul32, ssa.OpMul64, ssa.OpAnd32, ssa.OpAnd64,
		ssa.OpOr32, ssa.OpOr64, ssa.OpXor32, ssa.OpXor64,
		ssa.OpShl32, ssa.OpShl64, ssa.OpShrS32, ssa.OpShrS64:
		for _, a := range v.Args {
			if runtimeValue(a) {
				return true
			}
		}
	}
	return false
}

// goConstF32 renders an f32 constant. Finite values are emitted as
// float32(<lit>); NaN/Inf/-0 bits go through math.Float32frombits because
// Go has no literal for them (`float32(-0)` is +0).
func goConstF32(v float32) ast.Expr {
	if floatNeedsBitsEmission(float64(v)) {
		return &ast.CallExpr{
			Fun: &ast.SelectorExpr{X: newID("math"), Sel: newID("Float32frombits")},
			Args: []ast.Expr{
				&ast.BasicLit{Kind: token.INT, Value: fmt.Sprintf("0x%x", math.Float32bits(v))},
			},
		}
	}
	return &ast.CallExpr{
		Fun: newID("float32"),
		Args: []ast.Expr{
			&ast.BasicLit{Kind: token.FLOAT, Value: strconv.FormatFloat(float64(v), 'g', -1, 32)},
		},
	}
}

// goConstF64 renders an f64 constant. Same NaN/Inf/-0 consideration as
// goConstF32.
func goConstF64(v float64) ast.Expr {
	if floatNeedsBitsEmission(v) {
		return &ast.CallExpr{
			Fun: &ast.SelectorExpr{X: newID("math"), Sel: newID("Float64frombits")},
			Args: []ast.Expr{
				&ast.BasicLit{Kind: token.INT, Value: fmt.Sprintf("0x%x", math.Float64bits(v))},
			},
		}
	}
	return &ast.CallExpr{
		Fun: newID("float64"),
		Args: []ast.Expr{
			&ast.BasicLit{Kind: token.FLOAT, Value: strconv.FormatFloat(v, 'g', -1, 64)},
		},
	}
}

// emitHelperCall renders an OpHelperCall as `helper(args...)`. The
// helper name lives in v.Aux; arguments are emitted in order. The
// helper is registered with the translator so its source is included.
func (em *ssaEmitter) emitHelperCall(v *ssa.Value, emit func(*ssa.Value) (ast.Expr, error)) (ast.Expr, error) {
	name, ok := v.Aux.(string)
	if !ok || name == "" {
		return nil, fmt.Errorf("ssa emit: OpHelperCall without name aux")
	}
	em.useHelper(name)
	args := make([]ast.Expr, len(v.Args))
	for i, a := range v.Args {
		e, err := emit(a)
		if err != nil {
			return nil, err
		}
		args[i] = e
	}
	return &ast.CallExpr{Fun: em.helperRef(name), Args: args}, nil
}

// emitInPlace returns the statement that computes v if it is a division or a
// conversion to an f16, and nil if not. As helpers they would be calls in every
// function that is large: there Go's compiler inlines only the smallest ones.
//
//	x, y := a, b
//	if y == 0 || y == -1 {
//		v = i32_div_s_by_0_or_neg1(x, y)
//	} else {
//		v = x / y
//	}
//
//	x, y := a, b
//	if y == 0 {
//		wasm_trap_div_zero()
//	}
//	v = int32(uint32(x) / uint32(y)) // no else: for Go, the function returns, and v needs a value
//
//	x := a
//	if x != x { // keeps the sign alone
//		v = int32(math.Float32bits(x)>>31<<15 | 0x7e00)
//	} else { // rounds to nearest, ties to even
//		v = int32(math.Float32bits(x+math.Float32frombits(f16Rounding[math.Float32bits(x)>>23][0])) -
//			f16Rounding[math.Float32bits(x)>>23][1])
//	}
func (em *ssaEmitter) emitInPlace(v *ssa.Value, emit func(*ssa.Value) (ast.Expr, error)) (ast.Stmt, error) {
	name, _ := v.Aux.(string)
	if v.Op != ssa.OpHelperCall {
		return nil, nil
	}
	dst, x, y := newID(varNameForValue(v)), newID("x"), newID("y")
	binary := func(x ast.Expr, op token.Token, y ast.Expr) ast.Expr { return &ast.BinaryExpr{X: x, Op: op, Y: y} }
	call := func(fun ast.Expr, args ...ast.Expr) ast.Expr { return &ast.CallExpr{Fun: fun, Args: args} }
	block := func(list ...ast.Stmt) *ast.BlockStmt { return &ast.BlockStmt{List: list} }
	var compute []ast.Stmt
	switch name {
	case "i32_div_s", "i64_div_s":
		trapping := name + "_by_0_or_neg1"
		em.useHelper(trapping)
		compute = []ast.Stmt{&ast.IfStmt{
			Cond: binary(binary(y, token.EQL, intLit(0)), token.LOR, binary(y, token.EQL, intLitSigned(-1))),
			Body: block(assign(dst, call(em.helperRef(trapping), x, y))),
			Else: block(assign(dst, binary(x, token.QUO, y))),
		}}
	case "i32_div_u_s", "i64_div_u_s":
		const trap = "wasm_trap_div_zero"
		em.useHelper(trap)
		unsigned := newID("uint32")
		if v.Type == ssa.TypeI64 {
			unsigned = newID("uint64")
		}
		compute = []ast.Stmt{
			&ast.IfStmt{Cond: binary(y, token.EQL, intLit(0)), Body: block(&ast.ExprStmt{X: call(em.helperRef(trap))})},
			assign(dst, call(goTypeForSSAType(v.Type), binary(call(unsigned, x), token.QUO, call(unsigned, y)))),
		}
	case "f32_to_f16_bits":
		em.useImport("math")
		ofMath := func(name string, x ast.Expr) ast.Expr {
			return call(&ast.SelectorExpr{X: newID("math"), Sel: newID(name)}, x)
		}
		ofTable := func(column int64) ast.Expr {
			row := binary(ofMath("Float32bits", x), token.SHR, intLit(23))
			return &ast.IndexExpr{X: &ast.IndexExpr{X: newID("f16Rounding"), Index: row}, Index: intLit(column)}
		}
		sign := binary(binary(ofMath("Float32bits", x), token.SHR, intLit(31)), token.SHL, intLit(15))
		sum := binary(x, token.ADD, ofMath("Float32frombits", ofTable(0)))
		compute = []ast.Stmt{&ast.IfStmt{
			Cond: binary(x, token.NEQ, x),
			Body: block(assign(dst, call(newID("int32"), binary(sign, token.OR, uintLit(0x7e00))))),
			Else: block(assign(dst, call(newID("int32"), binary(ofMath("Float32bits", sum), token.SUB, ofTable(1))))),
		}}
	default:
		return nil, nil
	}
	args := make([]ast.Expr, len(v.Args))
	for i, a := range v.Args {
		var err error
		if args[i], err = emit(a); err != nil {
			return nil, err
		}
	}
	operands := &ast.AssignStmt{Tok: token.DEFINE, Lhs: []ast.Expr{x, y}[:len(args)], Rhs: args}
	return block(append([]ast.Stmt{operands}, compute...)...), nil
}

// assign returns the assignment of x to dst.
func assign(dst, x ast.Expr) ast.Stmt {
	return &ast.AssignStmt{Tok: token.ASSIGN, Lhs: []ast.Expr{dst}, Rhs: []ast.Expr{x}}
}

// f16RoundingDecl declares the table of the conversion to an f16 (emitInPlace), if
// bodies, those of a package, use it. Each package has its own: the assembly can
// name no variable of another package. It is a literal because Go does not see
// that the assembly needs it, which can run before the variables of the package
// are initialized.
//
// For each sign and exponent of an f32 there are the bits of the number whose sum
// with it has no more of its mantissa than an f16, and what the bits of the sum
// are greater by than those of the f16.
func f16RoundingDecl(bodies []ast.Decl) []ast.Decl {
	used := false
	for _, d := range bodies {
		inspectVarIdents(d, func(id *ast.Ident) { used = used || id.Name == "f16Rounding" })
	}
	if !used {
		return nil
	}
	rows := make([]ast.Expr, 512)
	for i := range rows {
		sign, exp := uint32(i)>>8<<31, i&0xff-127
		add, f16 := uint32(0xff)<<23, uint32(0x7c00) // infinity
		if exp < -14 {
			add, f16 = (127-1)<<23, 0 // a multiple of 2^-24
		} else if exp <= 15 {
			add, f16 = uint32(exp+13+127)<<23, uint32(exp+14)<<10
		}
		rows[i] = &ast.CompositeLit{Elts: []ast.Expr{uintLit(uint64(sign | add)), uintLit(uint64((sign | add) - (sign>>16 | f16)))}}
	}
	row := &ast.ArrayType{Len: uintLit(2), Elt: newID("uint32")}
	return []ast.Decl{&ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{
		Names:  []*ast.Ident{newID("f16Rounding")},
		Values: []ast.Expr{&ast.CompositeLit{Type: &ast.ArrayType{Len: uintLit(512), Elt: row}, Elts: rows}},
	}}}}
}

// intLitSigned renders a signed integer literal AST node. Negative
// values are wrapped in a unary-minus on the positive magnitude so the
// resulting Go constant lifecycle (untyped int → cast) preserves
// correctness in contexts like `uint32(int32(-N))` — a bare
// `&ast.BasicLit{Kind: INT, Value: "-N"}` is treated by the
// type-checker as the unsigned representation directly and fails to
// fit narrower types.
func intLitSigned(n int64) ast.Expr {
	if n >= 0 {
		return &ast.BasicLit{Kind: token.INT, Value: strconv.FormatInt(n, 10)}
	}
	// math.MinInt64 cannot be negated within int64 range. Express it
	// as `-9223372036854775807 - 1` so the parse tree stays valid Go.
	if n == -1<<63 {
		return &ast.BinaryExpr{
			X:  &ast.UnaryExpr{Op: token.SUB, X: &ast.BasicLit{Kind: token.INT, Value: "9223372036854775807"}},
			Op: token.SUB,
			Y:  &ast.BasicLit{Kind: token.INT, Value: "1"},
		}
	}
	return &ast.UnaryExpr{
		Op: token.SUB,
		X:  &ast.BasicLit{Kind: token.INT, Value: strconv.FormatInt(-n, 10)},
	}
}

// binaryMode tells wrapBinary how to bridge wasm semantics to Go.
type binaryMode int

const (
	binaryDirect binaryMode = iota
	binaryUnsigned
	binaryShift
	binaryBoolCmp
)

func binarySSAOp(op ssa.Op) (token.Token, binaryMode, bool) {
	switch op {
	case ssa.OpAdd32, ssa.OpAdd64:
		return token.ADD, binaryDirect, true
	case ssa.OpSub32, ssa.OpSub64:
		return token.SUB, binaryDirect, true
	case ssa.OpMul32, ssa.OpMul64:
		return token.MUL, binaryDirect, true
	case ssa.OpAnd32, ssa.OpAnd64:
		return token.AND, binaryDirect, true
	case ssa.OpOr32, ssa.OpOr64:
		return token.OR, binaryDirect, true
	case ssa.OpXor32, ssa.OpXor64:
		return token.XOR, binaryDirect, true
	case ssa.OpShl32, ssa.OpShl64, ssa.OpShrS32, ssa.OpShrS64:
		return tokenShift(op), binaryShift, true
	case ssa.OpShrU32, ssa.OpShrU64:
		return token.SHR, binaryShift, true
	case ssa.OpEq32, ssa.OpEq64:
		return token.EQL, binaryBoolCmp, true
	case ssa.OpNe32, ssa.OpNe64:
		return token.NEQ, binaryBoolCmp, true
	case ssa.OpLtS32, ssa.OpLtS64:
		return token.LSS, binaryBoolCmp, true
	case ssa.OpLeS32, ssa.OpLeS64:
		return token.LEQ, binaryBoolCmp, true
	case ssa.OpLtU32, ssa.OpLtU64:
		return token.LSS, binaryBoolCmp | binaryMode(1<<4), true
	case ssa.OpLeU32, ssa.OpLeU64:
		return token.LEQ, binaryBoolCmp | binaryMode(1<<4), true
	}
	return token.ILLEGAL, 0, false
}

// emitShrU renders an unsigned shift-right (i32.shr_u / i64.shr_u) as
// `int32(uint32(lhs) >> (uint(rhs) % width))` (or the i64 analogue).
// unsignedInt converts lhs; a constant lhs goes through the ui32 / ui64
// helper, as `uint32(int32(-1))` does not compile.
func (em *ssaEmitter) emitShrU(lhs, rhs ast.Expr, v *ssa.Value) ast.Expr {
	width := int64(32)
	castOut := "int32"
	if v.Type == ssa.TypeI64 {
		width = 64
		castOut = "int64"
	}
	shifted := &ast.BinaryExpr{X: em.unsignedInt(v.Args[0], lhs), Op: token.SHR, Y: em.shiftCount(v.Args[1], rhs, width)}
	return &ast.CallExpr{Fun: newID(castOut), Args: []ast.Expr{shifted}}
}

func tokenShift(op ssa.Op) token.Token {
	switch op {
	case ssa.OpShl32, ssa.OpShl64:
		return token.SHL
	case ssa.OpShrS32, ssa.OpShrS64:
		return token.SHR
	case ssa.OpShrU32, ssa.OpShrU64:
		return token.SHR
	}
	return token.ILLEGAL
}

// hasVariableShl32Operand reports whether v is a 32-bit add, or, or xor
// with an operand that is a left shift by a count that is not a
// constant. Such an operation is emitted in 64 bits and truncated,
// which gives the same low 32 bits.
//
// The Go compiler's arm64 back end folds a left shift into the 32-bit
// ADD, ORR or EOR that uses it, and one of its rules for that folded
// form evaluates a bit-field width of zero when the count turned out to
// be the constant 0 only after the generic optimizations ran (the prove
// pass removed a branch): the compiler panics with "ARM(64) bit field
// width constant out of range" (go1.25 to go1.27). The rule applies to
// a 32-bit result only, so the 64-bit form never reaches it. A count
// that is a constant here is folded by the compiler's first pass and is
// not affected.
func hasVariableShl32Operand(v *ssa.Value) bool {
	switch v.Op {
	case ssa.OpAdd32, ssa.OpOr32, ssa.OpXor32:
	default:
		return false
	}
	for _, arg := range v.Args {
		if arg.Op == ssa.OpShl32 && arg.Args[1].Op != ssa.OpConst32 {
			return true
		}
	}
	return false
}

// wrapBinary renders a binary operation other than an unsigned
// comparison or right shift (emitOp routes those to unsignedCompare and
// emitShrU).
func (em *ssaEmitter) wrapBinary(mode binaryMode, lhs, rhs ast.Expr, tok token.Token, v *ssa.Value) ast.Expr {
	switch mode {
	case binaryDirect:
		if hasVariableShl32Operand(v) {
			wide := &ast.BinaryExpr{
				X:  &ast.CallExpr{Fun: newID("int64"), Args: []ast.Expr{lhs}},
				Op: tok,
				Y:  &ast.CallExpr{Fun: newID("int64"), Args: []ast.Expr{rhs}},
			}
			return &ast.CallExpr{Fun: newID("int32"), Args: []ast.Expr{wide}}
		}
		lhs, rhs = em.untypedOperands(v.Args[0], v.Args[1], lhs, rhs)
		return &ast.BinaryExpr{X: lhs, Op: tok, Y: rhs}
	case binaryShift:
		var width int64 = 32
		if v.Type == ssa.TypeI64 {
			width = 64
		}
		return &ast.BinaryExpr{X: lhs, Op: tok, Y: em.shiftCount(v.Args[1], rhs, width)}
	case binaryBoolCmp:
		lhs, rhs = em.untypedOperands(v.Args[0], v.Args[1], lhs, rhs)
		return em.boolToI32(&ast.BinaryExpr{X: lhs, Op: tok, Y: rhs})
	}
	return &ast.BinaryExpr{X: lhs, Op: tok, Y: rhs}
}

// boolToI32 turns a Go bool expression into the wasm i32 (0 or 1) a comparison
// leaves on the stack, via the b2i32 helper. It must not emit a func literal:
// see b2i32's comment in helpers/helpers.go for why an inline IIFE breaks the
// gcasm backend on large functions.
func (em *ssaEmitter) boolToI32(cond ast.Expr) ast.Expr {
	em.useHelper("b2i32")
	return &ast.CallExpr{Fun: em.helperRef("b2i32"), Args: []ast.Expr{cond}}
}

var _ = binaryUnsigned // not yet used; reserved for future ops

// markSimdCall records a SIMD helper call's v128 positions for the
// scalarization pass. skip counts synthetic leading args (the Module
// receiver of a memory helper) that are never v128.
func (em *ssaEmitter) markSimdCall(call *ast.CallExpr, name string, v *ssa.Value, skip int) {
	if em.simdCalls == nil {
		em.simdCalls = map[*ast.CallExpr]simdCallMark{}
	}
	mark := simdCallMark{name: name, resV128: v.Type == ssa.TypeV128, mem: skip == 1, args: make([]bool, skip+len(v.Args))}
	for i, a := range v.Args {
		mark.args[skip+i] = a.Type == ssa.TypeV128
	}
	em.simdCalls[call] = mark
}

// markSimdConst records a v128 constant literal for the scalarization pass.
func (em *ssaEmitter) markSimdConst(lit *ast.CompositeLit) {
	if em.simdConsts == nil {
		em.simdConsts = map[*ast.CompositeLit]bool{}
	}
	em.simdConsts[lit] = true
}
