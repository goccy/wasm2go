package codegen

import (
	"bytes"
	_ "embed"
	"fmt"
	"go/ast"
	"go/token"
	"slices"
	"text/template"

	"github.com/goccy/wasm2go/internal/ssa"
	"github.com/goccy/wasm2go/internal/wasm"
)

// The step budget (Options.StepBudget): the generated code counts its
// steps, and the host limits them, reads them, and stops the code from
// outside. steps.go.txt is the runtime and explains what a step is; this
// file decides where a function takes its steps and emits the
// statements that do it.
//
// A function that takes steps keeps its count in a local variable,
// stepsLocal, loaded from the instance at its entry. It takes a step,
// and tests the count, at each of its step blocks (stepBlocksOf), and
// takes one at each call, and those of a bulk instruction after it
// (bulkLength); with either of these it tests the count at its entry,
// too. Around a call the count goes through the instance (stored before,
// loaded after), where the callee and the host find it; it is stored at
// every return and throw.

//go:embed steps.go.txt
var stepsTmpl string

// stepsLocal is the per-function copy of the instance's step count. Like
// mBase, the name cannot collide with generated value names.
const stepsLocal = "__steps"

// stepsNames are the identifiers the step runtime takes from the
// emitting package.
type stepsNames struct {
	Pkg, Module         string
	Left, Slice, Shared string // Module's fields
	Budget, Out         string // the shared state's type, the slice-out function

	Threads bool   // the code can start threads
	Pool    string // Module's field of the threads
	Thread  string // the function called before a thread starts
}

// stepsRuntime renders the step runtime for the package pkg.
func (t *translator) stepsRuntime(pkg string) (map[string][]byte, error) {
	if !t.opts.StepBudget {
		return nil, nil
	}
	n := stepsNames{
		Pkg: pkg, Module: "Module",
		Left: t.fieldName("stepsLeft"), Slice: t.fieldName("stepsSlice"), Shared: t.fieldName("stepsShared"),
		Budget: "stepBudget", Out: "stepsOut",
		Threads: t.startsThreads(), Pool: t.fieldName("threads"), Thread: "stepsThread",
	}
	if t.multiPackage {
		n.Budget, n.Out, n.Thread = "StepBudget", "StepsOut", "StepsThread"
	}
	src, err := t.renderRuntime("steps.go", stepsTmpl, n)
	if err != nil {
		return nil, err
	}
	return map[string][]byte{"steps.go": src}, nil
}

// renderRuntime returns the file name of the output, rendered from the template
// text with data. The template's function name gives an unexported name as the
// package that holds the Module has it.
func (t *translator) renderRuntime(name, text string, data any) ([]byte, error) {
	tmpl, err := template.New(name).Funcs(template.FuncMap{"name": t.fieldName}).Parse(text)
	if err != nil {
		return nil, fmt.Errorf("wasm2go: runtime: %w", err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return nil, fmt.Errorf("wasm2go: runtime: %w", err)
	}
	src, err := runtimeSource(buf.Bytes())
	if err != nil {
		return nil, fmt.Errorf("wasm2go: runtime: %s: %w", name, err)
	}
	return src, nil
}

// startsThreads reports whether the code can start threads: it can ask for one,
// and has what one runs and the memory it needs (threadsError).
func (t *translator) startsThreads() bool {
	_, ok := t.funcExport("wasi_thread_start")
	return ok && len(t.mod.MemorySpace()) > 0 && slices.ContainsFunc(t.mod.Imports, importHandledInternally)
}

// threadsError reports why the threads of a module that imports thread-spawn
// cannot be translated: it calls thread-spawn without a memory, whose fields of
// the instance hold the threads, or a type is not that of the helper
// threadSpawn or of what it calls.
func (t *translator) threadsError() error {
	if !slices.ContainsFunc(t.mod.Imports, importHandledInternally) {
		return nil
	}
	arg := wasm.ValI32
	if t.threadStartArg64() {
		arg = wasm.ValI64
	}
	if start, _ := t.funcExport("wasi_thread_start"); t.startsThreads() && !slices.Equal(t.mod.FuncTypeOf(start).Params, []wasm.ValType{wasm.ValI32, arg}) {
		return fmt.Errorf("export wasi_thread_start: its parameters are not (i32, %s)", arg)
	}
	used, err := t.usedFuncs()
	if err != nil {
		return err
	}
	for _, exp := range t.mod.Exports {
		if exp.Kind == wasm.ExportFunc && (t.opts.EntryExports == nil || slices.Contains(t.opts.EntryExports, exp.Name)) {
			used = append(used, exp.Index)
		}
	}
	if t.mod.Start != nil {
		used = append(used, *t.mod.Start)
	}
	for _, funcIdx := range used {
		imp, ok := t.mod.FuncImport(funcIdx)
		if !ok || !importHandledInternally(imp) {
			continue
		}
		if len(t.mod.MemorySpace()) == 0 {
			return fmt.Errorf("import %s.%s: threads need a memory", imp.Module, imp.Name)
		}
		ft := t.mod.Types[imp.TypeIdx]
		if !slices.Equal(ft.Params, []wasm.ValType{arg}) || len(ft.Results) > 0 && !slices.Equal(ft.Results, []wasm.ValType{wasm.ValI32}) {
			return fmt.Errorf("import %s.%s: its type is not (%s) -> (i32)", imp.Module, imp.Name, arg)
		}
	}
	return nil
}

// stepBudgetType is the step runtime's shared-state type, as the
// current package names it.
func (t *translator) stepBudgetType() ast.Expr {
	if t.multiPackage {
		if t.currentChunk == chunkBase {
			return newID("StepBudget")
		}
		return &ast.SelectorExpr{X: newID("base"), Sel: newID("StepBudget")}
	}
	return newID("stepBudget")
}

// stepsOutRef is the step runtime's slice-out function, as the current
// package names it.
func (t *translator) stepsOutRef() ast.Expr {
	if t.multiPackage {
		if t.currentChunk == chunkBase {
			return newID("StepsOut")
		}
		return &ast.SelectorExpr{X: newID("base"), Sel: newID("StepsOut")}
	}
	return newID("stepsOut")
}

// stepBlocksOf are the blocks of f where a step is taken: the targets of
// the edges that go back to a block a depth-first walk from the entry
// has entered and not yet left. Every cycle of the graph has such an
// edge, whichever the walk, so every pass of every loop, reducible or
// not, goes through one of these blocks.
func stepBlocksOf(f *ssa.Func) map[ssa.BlockID]bool {
	if f == nil || f.Entry == nil {
		return nil
	}
	const (
		unseen = iota
		open
		done
	)
	state := map[ssa.BlockID]int{}
	var targets map[ssa.BlockID]bool
	// An explicit stack: a function can have more blocks than a
	// recursive walk would want to nest.
	type frame struct {
		b    *ssa.Block
		next int
	}
	stack := []frame{{b: f.Entry}}
	state[f.Entry.ID] = open
	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		if top.next == len(top.b.Succs) {
			state[top.b.ID] = done
			stack = stack[:len(stack)-1]
			continue
		}
		s := top.b.Succs[top.next].Block
		top.next++
		switch state[s.ID] {
		case unseen:
			state[s.ID] = open
			stack = append(stack, frame{b: s})
		case open:
			if targets == nil {
				targets = map[ssa.BlockID]bool{}
			}
			targets[s.ID] = true
		}
	}
	return targets
}

// isGuestCall reports whether v calls code that may take steps or read
// them: a function of the module, directly or through the table, or a
// host function.
func isGuestCall(v *ssa.Value) bool {
	switch v.Op {
	case ssa.OpCallDirect, ssa.OpCallIndirect, ssa.OpCallImport, ssa.OpTailCall:
		return true
	}
	return false
}

// bulkStep is how many bytes of a memory, or entries of a table, a bulk
// instruction writes for a step.
const bulkStep = 64

// bulkLength returns how many bytes or entries v writes, or nil if v is no bulk
// instruction or one that always writes fewer than a step's.
func bulkLength(v *ssa.Value) *ssa.Value {
	switch v.Op {
	case ssa.OpMemoryFill, ssa.OpMemoryCopy, ssa.OpMemoryInit, ssa.OpTableFill, ssa.OpTableCopy, ssa.OpTableInit:
		n := v.Args[2]
		if c, ok := constOf(n); !ok || c < 0 || c >= bulkStep {
			return n
		}
	}
	return nil
}

// planSteps decides, for the function about to be emitted, where it
// takes steps. A function with no step block, no call and no bulk
// instruction takes none and keeps no count.
func (em *ssaEmitter) planSteps(f *ssa.Func) {
	em.stepBlocks, em.stepsAtEntry, em.stepsOn = nil, false, false
	if em.t == nil || !em.t.opts.StepBudget {
		return
	}
	em.stepBlocks = stepBlocksOf(f)
	for _, b := range f.Blocks {
		for _, v := range b.Values {
			if isGuestCall(v) || bulkLength(v) != nil {
				em.stepsAtEntry = true
			}
		}
	}
	em.stepsOn = len(em.stepBlocks) > 0 || em.stepsAtEntry
}

// stepsField is `m.<field>` for a step field of the instance.
func (em *ssaEmitter) stepsField(name string) ast.Expr { return em.t.fieldRef(name) }

// stepsTest is `if __steps < 0 { __steps = stepsOut(m, __steps) }`.
func (em *ssaEmitter) stepsTest() ast.Stmt {
	return &ast.IfStmt{
		Cond: &ast.BinaryExpr{X: newID(stepsLocal), Op: token.LSS, Y: intLit(0)},
		Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{newID(stepsLocal)},
			Rhs: []ast.Expr{&ast.CallExpr{Fun: em.t.stepsOutRef(), Args: []ast.Expr{newID("m"), newID(stepsLocal)}}},
		}}},
	}
}

// stepsPrologue loads the count at the function's entry; a function
// that calls, or has a bulk instruction, tests it there too: recursion is
// a loop that has no step block, and so are the calls of a host.
func (em *ssaEmitter) stepsPrologue() []ast.Stmt {
	if !em.stepsOn {
		return nil
	}
	out := []ast.Stmt{
		&ast.AssignStmt{Tok: token.DEFINE, Lhs: []ast.Expr{newID(stepsLocal)}, Rhs: []ast.Expr{em.stepsField("stepsLeft")}},
		&ast.AssignStmt{Tok: token.ASSIGN, Lhs: []ast.Expr{newID("_")}, Rhs: []ast.Expr{newID(stepsLocal)}},
	}
	if em.stepsAtEntry {
		out = append(out, em.stepsTest())
	}
	em.markOffset(em.curFn.Entry.Offset, out...)
	return out
}

// stepsAtBlock takes a step at the start of blk if it is a step block.
func (em *ssaEmitter) stepsAtBlock(blk *ssa.Block) []ast.Stmt {
	if !em.stepsOn || !em.stepBlocks[blk.ID] {
		return nil
	}
	stmts := []ast.Stmt{&ast.IncDecStmt{X: newID(stepsLocal), Tok: token.DEC}, em.stepsTest()}
	em.markOffset(blk.Offset, stmts...)
	return stmts
}

// stepsBeforeCall takes the call's step and stores the count where the
// callee finds it.
func (em *ssaEmitter) stepsBeforeCall(v *ssa.Value) []ast.Stmt {
	if !em.stepsOn || !isGuestCall(v) {
		return nil
	}
	return []ast.Stmt{&ast.AssignStmt{
		Tok: token.ASSIGN,
		Lhs: []ast.Expr{em.stepsField("stepsLeft")},
		Rhs: []ast.Expr{&ast.BinaryExpr{X: newID(stepsLocal), Op: token.SUB, Y: intLit(1)}},
	}}
}

// stepsAfterCall loads the count the callee left.
func (em *ssaEmitter) stepsAfterCall(stmts []ast.Stmt, v *ssa.Value) []ast.Stmt {
	if !em.stepsOn || !isGuestCall(v) {
		return stmts
	}
	return append(stmts, &ast.AssignStmt{
		Tok: token.ASSIGN,
		Lhs: []ast.Expr{newID(stepsLocal)},
		Rhs: []ast.Expr{em.stepsField("stepsLeft")},
	})
}

// stepsAfterBulk takes the steps of a bulk instruction. What they spend
// of the slice is noticed at the next test.
func (em *ssaEmitter) stepsAfterBulk(stmts []ast.Stmt, v *ssa.Value, emit func(*ssa.Value) (ast.Expr, error)) ([]ast.Stmt, error) {
	n := bulkLength(v)
	if !em.stepsOn || n == nil {
		return stmts, nil
	}
	e, err := emit(n)
	if err != nil {
		return nil, err
	}
	return append(stmts, &ast.AssignStmt{
		Tok: token.SUB_ASSIGN,
		Lhs: []ast.Expr{newID(stepsLocal)},
		Rhs: []ast.Expr{&ast.CallExpr{Fun: newID("int64"), Args: []ast.Expr{
			&ast.BinaryExpr{X: em.unsignedInt(n, e), Op: token.QUO, Y: intLit(bulkStep)},
		}}},
	}), nil
}

// stepsStore stores the count where the caller finds it, before the
// function returns or throws.
func (em *ssaEmitter) stepsStore() []ast.Stmt {
	if !em.stepsOn {
		return nil
	}
	return []ast.Stmt{&ast.AssignStmt{
		Tok: token.ASSIGN,
		Lhs: []ast.Expr{em.stepsField("stepsLeft")},
		Rhs: []ast.Expr{newID(stepsLocal)},
	}}
}
