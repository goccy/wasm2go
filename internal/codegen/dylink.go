package codegen

import (
	"go/ast"
	"go/token"
	"strconv"
)

// emitDylink declares the constants for what a module for dynamic linking takes
// of the memory and the table that it imports: the host has to know that before it
// gives the module its place in them.
func (t *translator) emitDylink() []ast.Decl {
	d := t.mod.Dylink
	if d == nil {
		return nil
	}
	decl := &ast.GenDecl{
		Doc: &ast.CommentGroup{List: []*ast.Comment{
			{Text: "// What the module's section dylink.0 says: a module that imports __memory_base"},
			{Text: "// takes so many bytes from there on, which the host has to set to zero, and one that"},
			{Text: "// imports __table_base so many elements of the table. Both bases have to be"},
			{Text: "// multiples of their alignments."},
		}},
		Tok: token.CONST,
	}
	for _, c := range []struct {
		name  string
		value uint32
	}{
		{"DylinkMemorySize", d.MemorySize}, {"DylinkMemoryAlign", d.MemoryAlign},
		{"DylinkTableSize", d.TableSize}, {"DylinkTableAlign", d.TableAlign},
	} {
		decl.Specs = append(decl.Specs, &ast.ValueSpec{
			Names:  []*ast.Ident{newID(c.name)},
			Values: []ast.Expr{&ast.BasicLit{Kind: token.INT, Value: strconv.FormatUint(uint64(c.value), 10)}},
		})
	}
	return []ast.Decl{decl}
}
