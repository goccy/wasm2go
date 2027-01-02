package codegen

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"path"
	"slices"
)

// dropUnreached removes what nothing uses of the runtime of a package: of its
// main file's declarations decls, whose functions are those that the code
// asked for, the methods, and of the files of the maps runtime, which it
// changes, the functions and the methods. other has the package's other files.
//
// What is exported stays, and so does every function that has the name of
// something that stays, or is used, somewhere in it, whatever the name stands
// for there. So nothing that is used is missing, in the files of any platform:
// all of them count, whatever their build constraints. The assembly calls none
// of these functions by itself, only what the Go bodies of its functions call.
func dropUnreached(decls []ast.Decl, other map[string][]byte, runtime ...map[string][]byte) ([]ast.Decl, error) {
	fset := token.NewFileSet()
	parse := func(name string, src []byte) (*ast.File, error) {
		f, err := parser.ParseFile(fset, name, src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("wasm2go: runtime: %w", err)
		}
		return f, nil
	}

	// unreached has the functions that may go, by their names.
	unreached := map[string][]*ast.FuncDecl{}
	var reached []ast.Node
	add := func(d ast.Decl, mayGo func(*ast.FuncDecl) bool) {
		if fn, ok := d.(*ast.FuncDecl); ok && !fn.Name.IsExported() && mayGo(fn) {
			unreached[fn.Name.Name] = append(unreached[fn.Name.Name], fn)
			return
		}
		reached = append(reached, d)
	}
	for _, d := range decls {
		add(d, func(fn *ast.FuncDecl) bool { return fn.Recv != nil })
	}
	for name, src := range other {
		if path.Ext(name) != ".go" {
			continue
		}
		f, err := parse(name, src)
		if err != nil {
			return nil, err
		}
		reached = append(reached, f)
	}
	files := make([]map[string]*ast.File, len(runtime))
	for i, srcs := range runtime {
		files[i] = map[string]*ast.File{}
		for name, src := range srcs {
			f, err := parse(name, src)
			if err != nil {
				return nil, err
			}
			files[i][name] = f
			for _, d := range f.Decls {
				add(d, func(fn *ast.FuncDecl) bool { return fn.Recv != nil || fn.Name.Name != "init" })
			}
		}
	}

	for len(reached) > 0 {
		n := reached[len(reached)-1]
		reached = reached[:len(reached)-1]
		ast.Inspect(n, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				for _, fn := range unreached[id.Name] {
					reached = append(reached, fn)
				}
				delete(unreached, id.Name)
			}
			return true
		})
	}

	goes := func(d ast.Decl) bool {
		fn, ok := d.(*ast.FuncDecl)
		return ok && slices.Contains(unreached[fn.Name.Name], fn)
	}
	for i, srcs := range runtime {
		for name, f := range files[i] {
			if !slices.ContainsFunc(f.Decls, goes) {
				continue
			}
			comments := ast.NewCommentMap(fset, f, f.Comments)
			f.Decls = slices.DeleteFunc(f.Decls, goes)
			dropUnusedImports(fset, f)
			f.Comments = comments.Filter(f).Comments()
			var buf bytes.Buffer
			if err := format.Node(&buf, fset, f); err != nil {
				return nil, fmt.Errorf("wasm2go: runtime: %s: %w", name, err)
			}
			srcs[name] = buf.Bytes()
		}
	}
	return slices.DeleteFunc(decls, goes), nil
}

// dropUnusedImports removes the imports that f does not use, and the lines that
// they are on.
func dropUnusedImports(fset *token.FileSet, f *ast.File) {
	used := computeUsedIdents(f.Decls)
	f.Decls = slices.DeleteFunc(f.Decls, func(d ast.Decl) bool {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.IMPORT {
			return false
		}
		g.Specs = slices.DeleteFunc(g.Specs, func(s ast.Spec) bool {
			imports := collectImports([]*ast.GenDecl{{Specs: []ast.Spec{s}}})
			if slices.ContainsFunc(imports, func(i importInfo) bool { return i.alias == "_" || used[i.ident()] }) {
				return false
			}
			if g.Lparen.IsValid() {
				lines := fset.File(s.Pos())
				lines.MergeLine(lines.Line(s.Pos()))
			}
			return true
		})
		return len(g.Specs) == 0
	})
}
