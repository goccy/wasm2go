package codegen

import (
	"fmt"
	"go/ast"
	"go/token"
	"slices"

	"github.com/goccy/wasm2go/internal/lower"
	"github.com/goccy/wasm2go/internal/wasm"
)

// The host's implementation of an import module has a method for each global
// that the module imports from it and uses. The constructors call it once and
// keep what it returns in a field of the Module: the value of a constant, the
// address of a variable, which the host and other instances can use as well.

// importedGlobal is an imported global that the module uses.
type importedGlobal struct {
	wasm.Import
	// field is the global index that names the field: the first one if the
	// module imports the global more than once.
	field uint32
}

// findImports finds the globals and tables that the module has from the host.
func (t *translator) findImports() error {
	globals, tables, err := lower.UsedImports(t.mod, t.funcReachable)
	if err != nil {
		return err
	}
	if err := t.findImportedGlobals(globals); err != nil {
		return err
	}
	t.shareTags()
	return t.shareTables(tables)
}

// findImportedGlobals sets t.importedGlobals to those of used. It returns an
// error for a global that the host cannot give.
func (t *translator) findImportedGlobals(used map[uint32]wasm.Import) error {
	t.importedGlobals = map[uint32]importedGlobal{}
	fields := map[importKey]uint32{}
	for idx := range t.mod.NumImportedGlobals {
		imp, ok := used[idx]
		if !ok {
			continue
		}
		if servedByWASI(imp.Module) {
			return fmt.Errorf("import %s.%s: the wasi runtime has no globals", imp.Module, imp.Name)
		}
		if imp.Global.Type.IsTypedRef() { // see hasTypedRef
			return fmt.Errorf("import %q %q: a global with a typed reference is not supported", imp.Module, imp.Name)
		}
		if imp.Global.Mutable && slices.ContainsFunc(t.mod.Imports, importHandledInternally) {
			// Each thread has variables of its own, and the host gives one.
			return fmt.Errorf("import %q %q: an imported variable is not supported in a module that starts threads", imp.Module, imp.Name)
		}
		key := t.importKey(imp)
		if _, ok := fields[key]; !ok {
			fields[key] = idx
		}
		t.importedGlobals[idx] = importedGlobal{Import: imp, field: fields[key]}
	}
	return nil
}

// importedGlobalType returns the type of what the host gives for the imported
// global imp.
func importedGlobalType(imp wasm.Import) ast.Expr {
	typ := goTypeOf(imp.Global.Type)
	if imp.Global.Mutable {
		return &ast.StarExpr{X: typ}
	}
	return typ
}

// eachImportedGlobal calls f once for each imported global that the module
// uses, with the name of its field.
func (t *translator) eachImportedGlobal(f func(field string, imp wasm.Import)) {
	for idx := range t.mod.NumImportedGlobals {
		if g, ok := t.importedGlobals[idx]; ok && g.field == idx {
			f(fmt.Sprintf("g%d", idx), g.Import)
		}
	}
}

// initImportedGlobals returns the statements of a constructor that ask the
// host for the imported globals. A funcref is no function of the new instance:
// none has left it yet.
func (t *translator) initImportedGlobals() []ast.Stmt {
	var out []ast.Stmt
	t.eachImportedGlobal(func(field string, imp wasm.Import) {
		out = append(out, &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{t.fieldRef(field)},
			Rhs: []ast.Expr{t.importCall(imp, []ast.Expr{newID("m")})},
		})
	})
	return out
}

// forkImportedGlobals returns the statements that give c, a fork of m, the
// constants of m and copies of its variables.
func (t *translator) forkImportedGlobals() []ast.Stmt {
	var out []ast.Stmt
	t.eachImportedGlobal(func(field string, imp wasm.Import) {
		val := t.fieldRef(field)
		if imp.Global.Mutable {
			// A funcref of m is one of c in the copy.
			copied := t.enter(&ast.StarExpr{X: val}, imp.Global.Type)
			out = append(out, &ast.AssignStmt{Tok: token.DEFINE, Lhs: []ast.Expr{newID(field)}, Rhs: []ast.Expr{copied}})
			val = &ast.UnaryExpr{Op: token.AND, X: newID(field)}
		}
		out = append(out, &ast.AssignStmt{
			Tok: token.ASSIGN,
			Lhs: []ast.Expr{&ast.SelectorExpr{X: newID("c"), Sel: newID(t.fieldName(field))}},
			Rhs: []ast.Expr{val},
		})
	})
	return out
}

// globalField returns the field for the global at the given global index, and
// whether that is a pointer to it.
func (t *translator) globalField(idx uint32) (name string, pointer bool) {
	g, imported := t.importedGlobals[idx]
	if imported {
		idx = g.field
	}
	return fmt.Sprintf("g%d", idx), imported && g.Global.Mutable
}

// globalRef returns the expression of the global at the given global index.
func (t *translator) globalRef(idx uint32) ast.Expr {
	name, pointer := t.globalField(idx)
	if pointer {
		return &ast.ParenExpr{X: &ast.StarExpr{X: t.fieldRef(name)}}
	}
	return t.fieldRef(name)
}

// isOthersFuncref reports whether the global at the given global index is an
// imported variable with a funcref. It holds what others than the instance have
// (see enter).
func (t *translator) isOthersFuncref(idx uint32) bool {
	g, ok := t.importedGlobals[idx]
	return ok && g.Global.Mutable && g.Global.Type == wasm.ValFuncref
}

// mutableGlobals returns the global indexes of the variables of the module:
// its own, and the imported ones that it uses.
func (t *translator) mutableGlobals() []uint32 {
	var out []uint32
	for idx := range t.mod.NumImportedGlobals {
		if g, ok := t.importedGlobals[idx]; ok && g.field == idx && g.Global.Mutable {
			out = append(out, idx)
		}
	}
	for i, g := range t.mod.Globals {
		if g.Type.Mutable {
			out = append(out, t.mod.NumImportedGlobals+uint32(i))
		}
	}
	return out
}
