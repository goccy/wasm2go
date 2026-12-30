package codegen

import (
	"fmt"
	"go/ast"
)

// exportFunc is the function that the generated package has for an export: a
// method of the Module or, in several packages, a function of the main one.
type exportFunc struct {
	export string // the name of the export
	decl   *ast.FuncDecl
}

// nameExports names the functions of exports like the exports, in their order
// and changed where something else has the name. decls are what the main
// package declares.
func (t *translator) nameExports(exports []exportFunc, decls []ast.Decl) {
	taken := nameSpace{}
	if t.multiPackage {
		for _, d := range decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				taken[d.Name.Name] = true
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						taken[spec.Name.Name] = true
					case *ast.ValueSpec:
						for _, name := range spec.Names {
							taken[name.Name] = true
						}
					}
				}
			}
		}
	} else {
		taken = t.moduleNames(decls)
	}
	for _, e := range exports {
		name := ExportMethodName(e.export)
		e.decl.Name = newID(taken.unique(name))
		if e.decl.Name.Name != name {
			e.decl.Doc = &ast.CommentGroup{List: []*ast.Comment{{
				Text: fmt.Sprintf("// %s is the export %q.", e.decl.Name.Name, e.export),
			}}}
		}
	}
}
