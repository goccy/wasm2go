package codegen

import (
	"go/ast"
	"go/token"
	"strconv"
)

// The names of a package of function bodies (multi-package output). An access
// of memory spells two types, unsafe.Add and often the constant table; in a
// large module that was a fifth of the source. So such a package declares
// short names for them, and its bodies use those:
//
//	*(*int32)(unsafe.Add(a, uint32(b)+4))    *I(p.Add(a, u(b)+4))
//
// They denote the same types, so gc compiles the same code (it may order
// independent instructions of a very long line differently, as it breaks ties
// by the column). The names are free: the emitters give no other thing a name
// of one letter except m, the parameter, and shortenNames, which does, comes
// after them. A single-package output keeps the long names: its package is also
// the user's.

// bodyTypes are the types with a short name, one for the type and one for the
// pointer to it.
var bodyTypes = []struct{ typ, short, pointer string }{
	{"int32", "i", "I"},
	{"uint32", "u", "U"},
	{"int64", "j", "J"},
	{"uint64", "v", "V"},
	{"uint8", "b", "B"},
	{"int8", "s", "S"},
	{"uint16", "h", "H"},
	{"int16", "t", "T"},
	{"float32", "f", "F"},
	{"float64", "d", "D"},
}

const (
	bodyUnsafe = "p" // the import of unsafe
	bodyConsts = "k" // _consts
)

// inBodyPackage reports whether what is emitted now goes into a package of
// function bodies.
func (t *translator) inBodyPackage() bool {
	return t.multiPackage && t.currentChunk >= 0
}

// nameLocals gives the locals of fd, a function the module defines, their
// names in the output, after those of its package.
func (t *translator) nameLocals(fd *ast.FuncDecl) {
	if !t.inBodyPackage() {
		shortenNames(fd)
		return
	}
	useBodyNames(fd.Body)
	// An import counts as used by its name alone (computeUsedIdents), so no
	// local may get it, not even where the function does not use the import.
	shortenNames(fd, bodyUnsafe)
}

// useBodyNames puts the short names into body.
func useBodyNames(body *ast.BlockStmt) {
	short := map[string]string{"unsafe": bodyUnsafe, "_consts": bodyConsts}
	pointer := map[string]string{}
	for _, t := range bodyTypes {
		short[t.typ] = t.short
		pointer[t.typ] = t.pointer
	}
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if paren, ok := call.Fun.(*ast.ParenExpr); ok {
				if star, ok := paren.X.(*ast.StarExpr); ok {
					if id, ok := star.X.(*ast.Ident); ok && pointer[id.Name] != "" {
						call.Fun = newID(pointer[id.Name])
					}
				}
			}
		}
		return true
	})
	inspectVarIdents(body, func(id *ast.Ident) {
		if s := short[id.Name]; s != "" {
			id.Name = s
		}
	})
}

// bodyNameDecls declares the short names of the types.
func bodyNameDecls() ast.Decl {
	d := &ast.GenDecl{Tok: token.TYPE, Lparen: 1}
	for _, t := range bodyTypes {
		d.Specs = append(d.Specs,
			&ast.TypeSpec{Name: newID(t.short), Assign: 1, Type: newID(t.typ)},
			&ast.TypeSpec{Name: newID(t.pointer), Assign: 1, Type: &ast.StarExpr{X: newID(t.typ)}})
	}
	return d
}

// bodyUnsafeImport imports unsafe under its short name.
func bodyUnsafeImport() *ast.ImportSpec {
	return &ast.ImportSpec{
		Name: newID(bodyUnsafe),
		Path: &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote("unsafe")},
	}
}
