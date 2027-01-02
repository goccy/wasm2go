package codegen

import (
	"fmt"
	"go/ast"
	"go/token"
	"slices"

	"github.com/goccy/wasm2go/internal/wasm"
)

// The names of imports are any strings. A Go name made of one is changed
// where another import, or something the generated package has of its own, has
// that name.

// nameSpace holds the names taken in a scope.
type nameSpace map[string]bool

// unique takes name, or name with the first number that makes it a name not
// taken yet, and returns it.
func (ns nameSpace) unique(name string) string {
	u := name
	for n := 2; ns[u]; n++ {
		u = fmt.Sprintf("%s_%d", name, n)
	}
	ns[u] = true
	return u
}

// importNames are the Go names of what the module imports.
type importNames struct {
	// ifaces, fields and params have, for each import module, the names of
	// its interface, and of the Module's field and the constructors'
	// parameter that hold the host's implementation. Each field and
	// parameter is one node of the syntax tree wherever it stands, whose
	// name is final when resolveImportNames has run.
	ifaces         map[string]string
	fields, params map[string]*ast.Ident
	// methods has the interfaces' methods.
	methods map[importKey]string
}

// importKey is what makes two imports the same: a module can import a function,
// a global or a table more than once, and may give one of the first two another
// type then.
type importKey struct {
	module, name    string
	kind            wasm.ImportKind
	params, results string          // of a function or a tag
	global          wasm.GlobalType // of a global
}

func (t *translator) importKey(imp wasm.Import) importKey {
	key := importKey{module: servingModule(imp.Module), name: imp.Name, kind: imp.Kind, global: imp.Global}
	if imp.Kind == wasm.ImportFunc && !servedByWASI(imp.Module) { // whose functions have one type each
		ft := t.mod.Types[imp.TypeIdx]
		key.params, key.results = string(ft.Params), string(ft.Results)
	}
	if imp.Kind == wasm.ImportTag {
		key.params = string(t.mod.Types[imp.Tag.TypeIdx].Params)
	}
	return key
}

// nameImports sets t.importNames.
func (t *translator) nameImports() {
	n := importNames{ifaces: map[string]string{}, fields: map[string]*ast.Ident{}, params: map[string]*ast.Ident{}, methods: map[importKey]string{}}
	ifaces, methods := nameSpace{}, map[string]nameSpace{}
	for _, mod := range t.importedModules {
		id := MangleID(mod)
		// The assembly bundle finds the interfaces by the end of their names.
		n.ifaces[mod] = ifaces.unique(capitalize(id)) + "Imports"
		n.fields[mod], n.params[mod] = newID(t.fieldName(id)), newID(id)
		methods[mod] = nameSpace{}
	}
	for _, imp := range t.hostImports() {
		key := t.importKey(imp)
		if _, ok := n.methods[key]; !ok {
			n.methods[key] = methods[key.module].unique(t.importMethodStem(imp))
		}
	}
	t.importNames = n
}

// hostImports returns the imports that are methods of the host's
// implementations: the functions other than those handled internally, and the
// globals and tables that the module uses.
func (t *translator) hostImports() []wasm.Import {
	var out []wasm.Import
	globals := uint32(0)
	for _, imp := range t.mod.Imports {
		switch imp.Kind {
		case wasm.ImportFunc:
			if !importHandledInternally(imp) {
				out = append(out, imp)
			}
		case wasm.ImportGlobal:
			if _, ok := t.importedGlobals[globals]; ok {
				out = append(out, imp)
			}
			globals++
		case wasm.ImportTable:
			if imp.Table.Shared {
				out = append(out, imp)
			}
		}
	}
	return out
}

// addVariable adds to idents those in scope that are the variable v, which
// scope declares after it has evaluated the values.
func addVariable(idents map[*ast.Ident]bool, scope ast.Node, v *ast.Ident, values []ast.Expr) {
	ast.Inspect(scope, func(n ast.Node) bool {
		if e, ok := n.(ast.Expr); ok && slices.Contains(values, e) {
			return false
		}
		if id, ok := n.(*ast.Ident); ok && id.Name == v.Name {
			idents[id] = true
		}
		return true
	})
}

// moduleNames returns the names of the Module's fields and methods in decls,
// other than those of the fields for import modules.
func (t *translator) moduleNames(decls []ast.Decl) nameSpace {
	// Module__size in the compiler's go_asm.h is the size of the Module, and
	// would be the offset of a field _size, too.
	names := nameSpace{"_": true, "_size": true}
	if t.opts.StepBudget {
		for _, method := range []string{"Interrupt", "SetStepLimit", "Steps"} { // of steps.go.txt
			names[method] = true
		}
	}
	imported := map[*ast.Ident]bool{}
	for _, field := range t.importNames.fields {
		imported[field] = true
	}
	for _, d := range decls {
		switch d := d.(type) {
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if ts, ok := spec.(*ast.TypeSpec); ok && ts.Name.Name == "Module" {
					for _, f := range ts.Type.(*ast.StructType).Fields.List {
						for _, name := range f.Names {
							if !imported[name] {
								names[name.Name] = true
							}
						}
					}
				}
			}
		case *ast.FuncDecl:
			if d.Recv == nil {
				continue
			}
			if star, ok := d.Recv.List[0].Type.(*ast.StarExpr); ok {
				if id, ok := star.X.(*ast.Ident); ok && id.Name == "Module" {
					names[d.Name.Name] = true
				}
			}
		}
	}
	return names
}

// resolveImportNames changes the names of the fields and of the parameters
// that hold the implementations of the import modules where something else has
// them. decls have the Module, its methods and its constructors.
func (t *translator) resolveImportNames(decls []ast.Decl) {
	fields, params := t.moduleNames(decls), nameSpace{"_": true}
	imported := map[*ast.Ident]bool{}
	for _, mod := range t.importedModules {
		imported[t.importNames.fields[mod]], imported[t.importNames.params[mod]] = true, true
	}
	// constructor takes the names of a constructor's other parameters, and
	// those its body uses that a parameter of the same name would hide.
	constructor := func(fd *ast.FuncDecl) {
		for _, p := range fd.Type.Params.List {
			if name := p.Names[0]; !imported[name] {
				params[name.Name] = true
			}
		}
		visible := map[*ast.Ident]bool{} // whatever the parameters are called
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				visible[n.Sel] = true
			case *ast.IfStmt:
				if init, ok := n.Init.(*ast.AssignStmt); ok && init.Tok == token.DEFINE {
					for _, v := range init.Lhs {
						addVariable(visible, n, v.(*ast.Ident), init.Rhs)
					}
				}
			case *ast.FuncLit:
				for _, p := range n.Type.Params.List {
					for _, v := range p.Names {
						addVariable(visible, n, v, nil)
					}
				}
			case *ast.Ident:
				if !imported[n] && !visible[n] {
					params[n.Name] = true
				}
			}
			return true
		})
	}
	for _, d := range decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil {
			for _, p := range fd.Type.Params.List {
				if len(p.Names) > 0 && imported[p.Names[0]] {
					constructor(fd)
					break
				}
			}
		}
	}
	for _, mod := range t.importedModules {
		field, param := t.importNames.fields[mod], t.importNames.params[mod]
		field.Name, param.Name = fields.unique(field.Name), params.unique(param.Name)
	}
}
