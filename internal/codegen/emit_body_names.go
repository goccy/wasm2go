package codegen

import (
	"go/ast"
	"go/token"
	"strconv"
)

// The names of the function bodies. An access of memory spells two types,
// unsafe.Add and often the constant table; in a large module that was a fifth
// of the source. So the package declares short names for them, and its bodies
// use those:
//
//	*(*int32)(unsafe.Add(a, uint32(b)+4))    *I(p.Add(a, u(b)+4))
//
// They denote the same types, so gc compiles the same code (it may order
// independent instructions of a very long line differently, as it breaks ties
// by the column).
//
// In a package of function bodies (multi-package output) the names are free:
// the emitters give no other thing a name of one letter except m, the
// parameter, and x and y, the operands of emitInPlace, and shortenNames, which
// does, comes after them. The package of a
// single-package output is also the user's: there each name begins with an
// underscore (*_I(_p.Add(a, _u(b)+4))), which shortenNames gives no local.

// bodyTypes are the types with a short name, one for the type and one for the
// pointer to it. Those with several bytes that the memory is read or written as
// have a name for that, too (see emit_byteorder.go).
var bodyTypes = []struct{ typ, short, pointer, load, value string }{
	{"int32", "i", "I", "L", "M"},
	{"uint32", "u", "U", "K", "X"},
	{"int64", "j", "J", "N", "Y"},
	{"uint64", "v", "V", "", ""},
	{"uint8", "b", "B", "", ""},
	{"int8", "s", "S", "", ""},
	{"uint16", "h", "H", "G", "W"},
	{"int16", "t", "T", "E", ""},
	{"float32", "f", "F", "P", "Q"},
	{"float64", "d", "D", "R", "Z"},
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
	littleEndianAccesses(fd.Body, "")
	short := map[string]string{"unsafe": bodyUnsafe, "_consts": bodyConsts}
	pointer := map[string]string{}
	for _, t := range bodyTypes {
		short[t.typ] = t.short
		pointer[t.typ] = t.pointer
	}
	useBodyNames(fd.Body, short, pointer)
	// An import counts as used by its name alone (computeUsedIdents), so no
	// local may get it, not even where the function does not use the import.
	shortenNames(fd, bodyUnsafe)
}

// nameInBodies puts the short names into the bodies of a single-package
// output, those of them whose uses save more than their declaration takes, and
// returns the declarations.
func nameInBodies(decls []ast.Decl) []ast.Decl {
	uses, pointerUses := map[string]int{}, map[string]int{}
	var bodies []*ast.BlockStmt
	for _, d := range decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
			bodies = append(bodies, fd.Body)
			littleEndianAccesses(fd.Body, "_")
			inspectPointerConversions(fd.Body, func(_ *ast.CallExpr, typ string) { pointerUses[typ]++ })
			inspectVarIdents(fd.Body, func(id *ast.Ident) { uses[id.Name]++ })
		}
	}
	short := map[string]string{}
	pointer := map[string]string{}
	// The file of the bodies imports unsafe under the short name instead. The
	// declarations of the assembly, one file for all architectures and one for
	// each, import it besides, if they hold a body that stays Go.
	unsafeName := "_" + bodyUnsafe
	if uses["unsafe"]*(len("unsafe")-len(unsafeName)) > len(unsafeName+" ")+3*len("\t"+unsafeName+" \"unsafe\"\n") {
		short["unsafe"] = unsafeName
	}
	var out []ast.Decl
	declare := func(to map[string]string, typ, name, spelled string, uses int) {
		name = "_" + name
		if uses*(len(spelled)-len(name)) <= len("\ntype  = \n")+len(name)+len(spelled) {
			return
		}
		to[typ] = name
		var denoted ast.Expr = newID(typ)
		if spelled != typ {
			denoted = &ast.StarExpr{X: denoted}
		}
		out = append(out, &ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{&ast.TypeSpec{Name: newID(name), Assign: 1, Type: denoted}}})
	}
	for _, t := range bodyTypes {
		declare(pointer, t.typ, t.pointer, "(*"+t.typ+")", pointerUses[t.typ])
		declare(short, t.typ, t.short, t.typ, uses[t.typ]-pointerUses[t.typ])
	}
	for _, b := range bodies {
		useBodyNames(b, short, pointer)
	}
	return out
}

// inspectPointerConversions calls f for each conversion (*typ)(x) in body.
func inspectPointerConversions(body *ast.BlockStmt, f func(conversion *ast.CallExpr, typ string)) {
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if typ := pointedType(call); typ != "" {
				f(call, typ)
			}
		}
		return true
	})
}

// pointedType returns typ if call is a conversion (*typ)(x), else "".
func pointedType(call *ast.CallExpr) string {
	if paren, ok := call.Fun.(*ast.ParenExpr); ok {
		if star, ok := paren.X.(*ast.StarExpr); ok {
			if id, ok := star.X.(*ast.Ident); ok {
				return id.Name
			}
		}
	}
	return ""
}

// useBodyNames puts names into body: short has them by the name they stand
// for, pointer by the type to a pointer of which they convert.
func useBodyNames(body *ast.BlockStmt, short, pointer map[string]string) {
	inspectPointerConversions(body, func(conversion *ast.CallExpr, typ string) {
		if s := pointer[typ]; s != "" {
			conversion.Fun = newID(s)
		}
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

// bodyUnsafeImport imports unsafe under its short name, name.
func bodyUnsafeImport(name string) *ast.ImportSpec {
	return &ast.ImportSpec{
		Name: newID(name),
		Path: &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote("unsafe")},
	}
}
