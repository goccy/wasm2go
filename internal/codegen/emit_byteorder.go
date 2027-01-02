package codegen

import (
	_ "embed"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
)

// The byte order of the memory. That of WebAssembly is little-endian on every
// CPU, and an access through a pointer has the order of the CPU. So the bodies
// write the accesses of several bytes in a way that means one thing for a
// little-endian CPU and another for a big-endian one:
//
//	x = *_L(p)        instead of    x = *(*int32)(p)
//	*_I(p) = _M(x)                  *(*int32)(p) = x
//
//	x = _M(atomic.LoadInt32(_I(p)))        x = int32(atomic.LoadInt32((*int32)(p)))
//	atomic.StoreInt32(_I(p), _M(x))        atomic.StoreInt32((*int32)(p), int32(x))
//
// A file for little-endian CPUs declares _L and _M as other names of the types
// *int32 and int32. They are conversions then, and gc compiles what it does
// without them. A file for big-endian CPUs declares functions: _L returns a
// pointer to the value with its bytes reversed, and _M returns x with its
// bytes reversed. The names are in bodyTypes, and have the underscore in the
// package of a single-package output only, as the others there.
//
// The helpers for the other atomic instructions use names of the same two
// files, always with the underscore.

//go:embed helpers/linearmem_little.go
var linearMemLittleSrc string

//go:embed helpers/linearmem_big.go
var linearMemBigSrc string

// littleEndianAccesses writes the accesses of the memory in body so, with
// prefix before the names.
func littleEndianAccesses(body *ast.BlockStmt, prefix string) {
	load, value := map[string]string{}, map[string]string{}
	for _, t := range bodyTypes {
		if t.load != "" {
			load[t.typ] = prefix + t.load
		}
		if t.value != "" {
			value[t.typ] = prefix + t.value
		}
	}
	seen := map[ast.Node]bool{} // stores, and their left sides, which are no loads
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			typ := accessedType(n.Lhs[0])
			if value[typ] != "" && !seen[n] {
				seen[n], seen[n.Lhs[0]] = true, true
				n.Rhs[0] = storedValue(n.Rhs[0], typ, value[typ])
			}
		case *ast.StarExpr:
			if name := load[accessedType(n)]; name != "" && !seen[n] {
				n.X.(*ast.CallExpr).Fun = newID(name)
			}
		}
		return true
	})
}

// atomicValue returns e, the value that an atomic load or store of the type typ
// reads or writes, under the name of _M or _Y in the package that is emitted now.
func (t *translator) atomicValue(typ string, e ast.Expr) ast.Expr {
	name := "_"
	if t.inBodyPackage() {
		name = ""
	}
	for _, b := range bodyTypes {
		if b.typ == typ {
			name += b.value
		}
	}
	return &ast.CallExpr{Fun: newID(name), Args: []ast.Expr{e}}
}

// accessedType returns the type of an access of the memory as derefExpr makes
// it, or "" if e is something else.
func accessedType(e ast.Expr) string {
	if star, ok := e.(*ast.StarExpr); ok {
		if conv, ok := star.X.(*ast.CallExpr); ok {
			return pointedType(conv)
		}
	}
	return ""
}

// storedValue returns v, the value that a store of the type typ writes, under
// name, which reverses the bytes on a big-endian CPU.
func storedValue(v ast.Expr, typ, name string) ast.Expr {
	if lit, ok := v.(*ast.BasicLit); ok && lit.Value == "0" {
		return v // the same in both orders
	}
	if conv, ok := v.(*ast.CallExpr); ok && (typ == "uint16" || typ == "uint32") {
		// The store of a part of an integer: the name takes the place of the
		// conversion (see emitMemStoreStmt).
		conv.Fun = newID(name)
		return conv
	}
	return &ast.CallExpr{Fun: newID(name), Args: []ast.Expr{v}}
}

// appendByteOrderFiles adds to files, for the package pkg in dir, those that
// declare the names for the accesses of the memory which decls, the function
// bodies and helpers of the package, have.
func appendByteOrderFiles(files map[string][]byte, dir, pkg, prefix string, decls []ast.Decl) error {
	named := map[string]bool{} // what is called, and the conditions
	for _, d := range decls {
		ast.Inspect(d, func(n ast.Node) bool {
			var e ast.Expr
			switch n := n.(type) {
			case *ast.CallExpr:
				e = n.Fun
			case *ast.IfStmt:
				e = n.Cond
			}
			if id, ok := e.(*ast.Ident); ok {
				named[id.Name] = true
			}
			return true
		})
	}
	for name, src := range map[string]string{"linearmem_little.go": linearMemLittleSrc, "linearmem_big.go": linearMemBigSrc} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		used := slices.DeleteFunc(f.Decls, func(d ast.Decl) bool {
			var id *ast.Ident
			switch d := d.(type) {
			case *ast.FuncDecl:
				id = d.Name
			case *ast.GenDecl:
				switch spec := d.Specs[0].(type) {
				case *ast.TypeSpec:
					id = spec.Name
				case *ast.ValueSpec:
					id = spec.Names[0]
				default:
					return true // the imports
				}
			}
			id.Name = prefix + strings.TrimPrefix(id.Name, "_")
			return !named[id.Name]
		})
		if len(used) == 0 {
			return nil
		}
		constraint, _, _ := strings.Cut(src, "\n")
		files[dir+name], err = renderFile(fset, pkg, constraint, used, []importInfo{{path: "math"}, {path: "math/bits"}, {path: "unsafe"}})
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}
