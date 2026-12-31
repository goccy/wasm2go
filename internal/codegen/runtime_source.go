package codegen

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"regexp"
	"slices"
)

// The runtime of a generated package (the helpers, the WASI implementation,
// the linear memory's allocation, the shared images, the step budget) is
// ordinary Go in this repository, commented for whoever changes it here.
// Those comments stay here: in the output, which nobody edits, they were more
// than half of a small module. The output keeps what is read there: the
// directives, the line that marks a file as generated, and the documentation
// of the names the output exports.

// generatedLine is the line that marks a file as generated, as the go command
// defines it ("go help generate").
var generatedLine = regexp.MustCompile(`^// Code generated .* DO NOT EDIT\.$`)

// runtimeSource returns src, a Go file of the runtime, as the output carries
// it.
func runtimeSource(src []byte) ([]byte, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "runtime.go", src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := writeOutputFile(&buf, fset, f); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writeOutputFile writes f, a Go file of the output, without its internal
// comments, which it removes from f.
func writeOutputFile(w io.Writer, fset *token.FileSet, f *ast.File) error {
	docs := map[*ast.CommentGroup]bool{}
	ast.Walk(commentVisitor{docs: docs, public: true}, f)
	f.Comments = slices.DeleteFunc(f.Comments, func(g *ast.CommentGroup) bool {
		return !docs[g] && !keepDirectives(g)
	})
	return format.Node(w, fset, f)
}

// keepDirectives removes the comments of g that are neither a directive nor
// the generatedLine, and reports whether one is left.
func keepDirectives(g *ast.CommentGroup) bool {
	g.List = slices.DeleteFunc(g.List, func(c *ast.Comment) bool {
		_, directive := ast.ParseDirective(c.Slash, c.Text)
		return !directive && !generatedLine.MatchString(c.Text)
	})
	return len(g.List) > 0
}

// commentVisitor removes the internal comments of a file's nodes, and collects
// the documentation of its exported names in docs. public is whether an
// exported name declared here is one of the package's: not in a function, nor
// in a type that is not exported.
type commentVisitor struct {
	docs   map[*ast.CommentGroup]bool
	public bool
}

func (v commentVisitor) Visit(n ast.Node) ast.Visitor {
	switch n := n.(type) {
	case *ast.File:
		v.comments(false, &n.Doc)
	case *ast.FuncDecl:
		v.comments(v.public && n.Name.IsExported() &&
			(n.Recv == nil || ast.IsExported(receiverTypeName(n.Recv.List[0].Type))), &n.Doc)
		v.public = false
	case *ast.FuncLit:
		v.public = false
	case *ast.GenDecl:
		v.comments(v.public && slices.ContainsFunc(n.Specs, exportedSpec), &n.Doc)
	case *ast.ImportSpec:
		v.comments(false, &n.Doc, &n.Comment)
	case *ast.TypeSpec:
		v.public = v.public && exportedSpec(n)
		v.comments(v.public, &n.Doc, &n.Comment)
	case *ast.ValueSpec:
		v.public = v.public && exportedSpec(n)
		v.comments(v.public, &n.Doc, &n.Comment)
	case *ast.Field:
		v.public = v.public && (len(n.Names) == 0 || slices.ContainsFunc(n.Names, (*ast.Ident).IsExported))
		v.comments(v.public, &n.Doc, &n.Comment)
	}
	return v
}

// comments handles the comments a node holds in fields.
func (v commentVisitor) comments(public bool, fields ...**ast.CommentGroup) {
	for _, g := range fields {
		if *g == nil {
			continue
		}
		if public {
			v.docs[*g] = true
		} else if !keepDirectives(*g) {
			*g = nil
		}
	}
}

// exportedSpec reports whether s declares an exported name.
func exportedSpec(s ast.Spec) bool {
	switch s := s.(type) {
	case *ast.TypeSpec:
		return s.Name.IsExported()
	case *ast.ValueSpec:
		return slices.ContainsFunc(s.Names, (*ast.Ident).IsExported)
	}
	return false
}
