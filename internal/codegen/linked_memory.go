package codegen

import (
	_ "embed"
	"encoding/binary"
	"fmt"
	"go/ast"
	"go/token"
	"slices"

	"github.com/goccy/wasm2go/internal/wasm"
)

// A linear memory that instances of several modules have is a *LinkedMemory
// (linkedmemory.go.txt), a type that is the same in every package with a memory
// of that address type. A memory that the entry exports name has an accessor
// that returns it, and a module that imports a memory a constructor that takes
// it, NewWithLinkedMemory. The code finds the memory in the fields of its
// instance as always, which memory.grow sets in every instance that has the
// memory.
//
// This is not for shared memories (the threads proposal), which instances of
// one module can have together (JoinAgent), nor for modules that start threads:
// each of those has a copy of the instance, which would not see the memory grow.

//go:embed linkedmemory.go.txt
var linkedMemoryTmpl string

func (t *translator) importsLinkedMemory() bool {
	return t.mod.NumImportedMems > 0 && !t.memoryIsShared() && !t.startsThreads()
}

func (t *translator) exportsLinkedMemory() bool {
	return !t.memoryIsShared() && !t.startsThreads() && slices.ContainsFunc(t.mod.Exports, func(exp wasm.Export) bool {
		return exp.Kind == wasm.ExportMemory && slices.Contains(t.opts.EntryExports, exp.Name)
	})
}

// linksMemory reports whether instances of other modules can have the memory.
func (t *translator) linksMemory() bool { return t.importsLinkedMemory() || t.exportsLinkedMemory() }

// memoryGrowRef names the function memory.grow lowers to.
func (t *translator) memoryGrowRef() ast.Expr {
	if t.linksMemory() {
		return t.helperRef("growLinked")
	}
	return t.helperRef(t.memoryGrowHelper())
}

func (t *translator) linkedMemoryType() ast.Expr {
	return &ast.StarExpr{X: t.baseRef("LinkedMemory")}
}

// linkedMemoryRuntime renders the runtime of such a memory for the package pkg.
func (t *translator) linkedMemoryRuntime(pkg string) (map[string][]byte, error) {
	if !t.linksMemory() {
		return nil, nil
	}
	data := struct {
		Pkg, Pages, Grow          string
		Mem64, Exported, Imported bool
		Min, Max                  uint64
		Small, Large, Short       string // the messages of the constructor's panics
	}{
		Pkg: pkg, Pages: t.pagesType(), Grow: t.memoryGrowHelper(),
		Mem64: t.mod.Memory64(), Exported: t.exportsLinkedMemory(), Imported: t.importsLinkedMemory(),
		Min: t.mod.MemorySpace()[0].Limits.Min * 65536, Max: t.memoryMax(),
	}
	if !data.Mem64 {
		// The code for a memory that begins above that does not rely on it (see
		// simdBoundsMemOK).
		data.Max = max(min(data.Max, wasmMemHardCapBytes), data.Min)
	}
	if i := slices.IndexFunc(t.mod.Imports, func(imp wasm.Import) bool { return imp.Kind == wasm.ImportMemory }); i >= 0 {
		name := fmt.Sprintf("wasm2go: import %q %q: the memory", t.mod.Imports[i].Module, t.mod.Imports[i].Name)
		data.Small = fmt.Sprintf("%s has less than %d bytes, which the module declares", name, data.Min)
		data.Large = fmt.Sprintf("%s can have more than %d bytes, the module's limit", name, data.Max)
		data.Short = fmt.Sprintf("%s can only have less than %d bytes, the module's limit, which needs -memory64-instance-limit", name, data.Max)
	}
	src, err := t.renderRuntime("linkedmemory.go", linkedMemoryTmpl, data)
	if err != nil {
		return nil, err
	}
	return map[string][]byte{"linkedmemory.go": src}, nil
}

// ifLinked returns the statement of newWithMemory that runs then for a linked
// memory, and els, if there is one, for a memory of the caller.
func ifLinked(then ast.Stmt, els *ast.BlockStmt) ast.Stmt {
	s := &ast.IfStmt{
		Cond: &ast.BinaryExpr{X: newID("linked"), Op: token.NEQ, Y: newID("nil")},
		Body: &ast.BlockStmt{List: []ast.Stmt{then}},
	}
	if els != nil {
		s.Else = els
	}
	return s
}

// linkMemory returns the statement of newWithMemory that gives the instance the
// linked memory.
func (t *translator) linkMemory() ast.Stmt {
	return &ast.ExprStmt{X: &ast.CallExpr{Fun: t.helperRef("linkMemory"), Args: []ast.Expr{newID("m"), newID("linked")}}}
}

// linkData returns the statement of newWithMemory that copies the active data
// segments, which are at locs in blob: one by one in their order, as the memory
// keeps those before one that it does not have the place for, and what others
// have between them. Where they are is in a file, not in the code, which does
// not grow with their number.
func (t *translator) linkData(blob ast.Expr, locs []linkedData) ast.Stmt {
	const file = "segments.bin"
	var table []byte
	var memEnd uint64
	var blobEnd int
	for _, l := range locs {
		table = binary.AppendVarint(table, int64(l.memOff-memEnd))
		table = binary.AppendVarint(table, int64(l.start-blobEnd))
		table = binary.AppendUvarint(table, uint64(l.length))
		memEnd, blobEnd = l.memOff+uint64(l.length), l.start+l.length
	}
	t.sidecars[file] = table
	return &ast.ExprStmt{X: &ast.CallExpr{
		Fun:  t.helperRef("linkData"),
		Args: []ast.Expr{newID("m"), blob, newID("wasm2goData_" + sanitizeFilename(file))},
	}}
}

// linkedData is where an active data segment is: in the memory, and in the blob.
type linkedData struct {
	memOff uint64
	blobSpan
}
