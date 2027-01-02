package codegen

import (
	_ "embed"
	"go/ast"
	"go/token"
	"go/types"
	"slices"

	"github.com/goccy/wasm2go/internal/lower"
	"github.com/goccy/wasm2go/internal/wasm"
)

// A tag that others than the instance have is the address of a variable whose
// type is a function with the operands as parameters, a *func(int32) for one:
// a type that is the same in every package, whose values are the same only if
// the tags are. A tag that the entry exports name has an accessor that returns
// it, and a module that imports tags has LinkTags, which takes them: until then
// each one is a tag of its own.
//
// An exception of such a module leaves the instance as a panic with an
// *Exception (linkedtags.go.txt). One that a function of others panics with
// becomes the pending exception of an instance that has a handler, but only once
// LinkTags has been called, or from the start if the module imports no tag:
// takeFromOthers puts hosts of its own into the instance then, which call those
// that the constructor got. So an instance whose tags nobody links calls its
// host as if the module shared none.

//go:embed linkedtags.go.txt
var linkedTagsTmpl string

// shareTags marks the tags that others than the instance have: the imported
// ones, and those that the entry exports name.
func (t *translator) shareTags() {
	for i := range t.mod.Imports {
		imp := &t.mod.Imports[i]
		imp.Tag.Shared = imp.Kind == wasm.ImportTag
	}
	for i := range t.mod.Tags {
		t.mod.Tags[i].Shared = slices.ContainsFunc(t.mod.Exports, func(exp wasm.Export) bool {
			return exp.Kind == wasm.ExportTag && exp.Index == t.mod.NumImportedTags+uint32(i) && slices.Contains(t.opts.EntryExports, exp.Name)
		})
	}
}

// others returns the functions of others that may throw, if the module shares
// a tag with them.
func (t *translator) others() lower.Others {
	o := lower.Others{Tables: t.callsOthers()}
	for idx := range t.mod.NumImportedFuncs {
		if imp, _ := t.mod.FuncImport(idx); !servedByWASI(imp.Module) && !importHandledInternally(imp) {
			o.Imports = append(o.Imports, idx)
		}
	}
	return o
}

// takenModules returns the import modules with functions whose exceptions the
// instance takes.
func (t *translator) takenModules() []string {
	var out []string
	for idx := range t.mod.NumImportedFuncs {
		imp, _ := t.mod.FuncImport(idx)
		if t.throwSet.TakesForeign() && t.throwSet.MayThrow(idx) && !slices.Contains(out, imp.Module) {
			out = append(out, imp.Module)
		}
	}
	return out
}

// takesFromTables reports whether the instance takes the exceptions of functions
// of others that it calls through a table. Whether it does so already is in the
// Module's field excOthers: a module need not have a host that could tell.
func (t *translator) takesFromTables() bool {
	return t.throwSet.TakesForeign() && t.callsOthers()
}

// deferTake returns the statement that makes what a function of others throws
// in the rest of the function the pending exception.
func (t *translator) deferTake() ast.Stmt {
	return &ast.DeferStmt{Call: &ast.CallExpr{Fun: t.helperRef("takeException"), Args: []ast.Expr{newID("m")}}}
}

// takeFromTable returns the first statement of a function that calls one of
// others in a table.
func (t *translator) takeFromTable() []ast.Stmt {
	if !t.takesFromTables() {
		return nil
	}
	return []ast.Stmt{&ast.IfStmt{Cond: t.fieldRef("excOthers"), Body: &ast.BlockStmt{List: []ast.Stmt{t.deferTake()}}}}
}

// takeFromOthers returns the call of the function that makes the instance m take
// the exceptions of others.
func (t *translator) takeFromOthers() []ast.Stmt {
	if !t.throwSet.TakesForeign() {
		return nil
	}
	return []ast.Stmt{&ast.ExprStmt{X: &ast.CallExpr{Fun: t.helperRef("takeFromOthers"), Args: []ast.Expr{newID("m")}}}}
}

func (t *translator) takingHost(mod string) string { return "taking" + t.importIfaceName(mod) }

// emitTakingHost emits the type of the host that an instance has for the import
// module mod when it takes the exceptions of others: a struct with the host that
// the constructor got.
func (t *translator) emitTakingHost(mod string) ast.Decl {
	return &ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{&ast.TypeSpec{
		Name: newID(t.takingHost(mod)),
		Type: &ast.StructType{Fields: &ast.FieldList{List: []*ast.Field{{
			Names: []*ast.Ident{newID("host")}, Type: newID(t.importIfaceName(mod)),
		}}}},
	}}}
}

// emitTakingMethod emits its method for imp, which has the signature sig.
func (t *translator) emitTakingMethod(imp wasm.Import, sig *ast.FuncType) ast.Decl {
	call := &ast.CallExpr{Fun: &ast.SelectorExpr{
		X: &ast.SelectorExpr{X: newID("h"), Sel: newID("host")}, Sel: newID(t.importMethodName(imp)),
	}}
	for _, p := range sig.Params.List {
		call.Args = append(call.Args, p.Names[0])
	}
	body := &ast.BlockStmt{List: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{call}}}}
	if sig.Results == nil {
		body.List[0] = &ast.ExprStmt{X: call}
	}
	if imp.Kind == wasm.ImportFunc {
		body.List = slices.Insert(body.List, 0, t.deferTake())
	}
	return &ast.FuncDecl{
		Recv: &ast.FieldList{List: []*ast.Field{{Names: []*ast.Ident{newID("h")}, Type: &ast.StarExpr{X: newID(t.takingHost(imp.Module))}}}},
		Name: newID(t.importMethodName(imp)),
		Type: sig,
		Body: body,
	}
}

func (t *translator) tagType(tag wasm.Tag) ast.Expr {
	return &ast.StarExpr{X: t.tagFunc(tag)}
}

func (t *translator) tagFunc(tag wasm.Tag) ast.Expr {
	return t.funcSignatureUnnamed(t.mod.Types[tag.TypeIdx], false)
}

// tagRef returns the variable that has the tag at the given tag index.
func (t *translator) tagRef(idx uint32) ast.Expr {
	return &ast.SelectorExpr{X: &ast.IndexExpr{X: t.fieldRef("excTags"), Index: uintLit(uint64(idx))}, Sel: newID("Tag")}
}

// eachImportedTag calls f for each imported tag with its tag index, and with the
// one of the first import of the same tag.
func (t *translator) eachImportedTag(f func(idx, first uint32, imp wasm.Import)) {
	firsts, idx := map[importKey]uint32{}, uint32(0)
	for _, imp := range t.mod.Imports {
		if imp.Kind != wasm.ImportTag {
			continue
		}
		key := t.importKey(imp)
		if _, ok := firsts[key]; !ok {
			firsts[key] = idx
		}
		f(idx, firsts[key], imp)
		idx++
	}
}

// emitLinkTags emits LinkTags for a module that imports tags.
func (t *translator) emitLinkTags() []ast.Decl {
	// A tag "fromOthers" of a module "take" must not hide the function that the
	// body calls.
	names, params := nameSpace{"takeFromOthers": true}, map[uint32]*ast.Ident{}
	var fields []*ast.Field
	var body []ast.Stmt
	t.eachImportedTag(func(idx, first uint32, imp wasm.Import) {
		if idx == first {
			params[idx] = newID(names.unique(MangleID(imp.Module) + t.importMethodStem(imp)))
			fields = append(fields, &ast.Field{Names: []*ast.Ident{params[idx]}, Type: t.tagType(imp.Tag)})
		}
		body = append(body, &ast.IfStmt{
			Cond: &ast.BinaryExpr{X: params[first], Op: token.NEQ, Y: newID("nil")},
			Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Tok: token.ASSIGN, Lhs: []ast.Expr{t.tagRef(idx)}, Rhs: []ast.Expr{params[first]}}}},
		})
	})
	if len(body) == 0 {
		return nil
	}
	fn := t.moduleFunc("LinkTags", fields, nil, append(body, t.takeFromOthers()...)...)
	fn.Doc = &ast.CommentGroup{List: []*ast.Comment{
		{Text: "// LinkTags makes the tags that the module imports those of another instance,"},
		{Text: "// which the function for its exported tag returns, or of the host (a new one is"},
		{Text: "// the new of its type). One that is nil stays a tag of m alone. Only from then"},
		{Text: "// on m catches exceptions of others. It is called before any other function of"},
		{Text: "// m."},
	}}
	return []ast.Decl{fn}
}

// linkedTagsRuntime renders the runtime of such tags for the package pkg.
func (t *translator) linkedTagsRuntime(pkg string) (map[string][]byte, error) {
	if !t.mod.SharesTags() {
		return nil, nil
	}
	type tag struct {
		Type  string
		Slots int
	}
	type host struct{ Field, Type string }
	data := struct {
		Pkg    string
		Tags   []tag
		Again  map[uint32]uint32 // the first import of each tag that is imported again
		Hosts  []host            // see emitTakingHost
		Tables bool              // see takesFromTables
	}{Pkg: pkg, Again: map[uint32]uint32{}, Tables: t.takesFromTables()}
	for _, mod := range t.takenModules() {
		data.Hosts = append(data.Hosts, host{t.importNames.fields[mod].Name, t.takingHost(mod)})
	}
	for _, tg := range t.mod.TagSpace() {
		data.Tags = append(data.Tags, tag{types.ExprString(t.tagFunc(tg)), lower.OperandSlots(t.mod.Types[tg.TypeIdx])})
	}
	t.eachImportedTag(func(idx, first uint32, _ wasm.Import) {
		if idx != first {
			data.Again[idx] = first
		}
	})
	src, err := t.renderRuntime("linkedtags.go", linkedTagsTmpl, data)
	if err != nil {
		return nil, err
	}
	return map[string][]byte{"linkedtags.go": src}, nil
}
