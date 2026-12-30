package transpile

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"strconv"
	"strings"

	"github.com/goccy/wasm2go/internal/codegen"
)

// addSourceLines puts line directives into the Go files of files, which are of
// the package importPath and those below it, so that the Go toolchain places
// the statements of the functions lines has where lines says, which is in the
// source the wasm was compiled from. Nothing may change the lines of the files
// afterwards.
func addSourceLines(files map[string][]byte, importPath string, lines map[string][]codegen.SourceLine) error {
	if len(lines) == 0 {
		return nil
	}
	for name, src := range files {
		if path.Ext(name) != ".go" {
			continue
		}
		out, err := withSourceLines(name, importPath, src, lines)
		if err != nil {
			return fmt.Errorf("wasm2go: %s: %w", name, err)
		}
		files[name] = out
	}
	return nil
}

// withSourceLines returns src, the source of the Go file at the path name, with
// the line directives: one before each statement that has a source line, and
// one from which on the lines are the file's own again before the next that has
// none, and after the function. They have the form /*line file:line:col*/, but
// before a case or a label, and after a function, that of a line
// //line file:line:col: gofmt leaves both where they are.
//
// No directive can go back to the name the compiler gave the file, and the
// compiler adds no directory to one: the file has the name it has with
// -trimpath, which begins with the import path.
func withSourceLines(name, importPath string, src []byte, lines map[string][]codegen.SourceLine) ([]byte, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution|parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var out strings.Builder
	done, added := 0, 0
	upTo := func(offset int) {
		out.Write(src[done:offset])
		done = offset
	}
	own := path.Join(importPath, name)
	for _, d := range file.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		stmts := lines[path.Join(path.Dir(name), fn.Name.Name)]
		if stmts == nil {
			continue
		}
		i := 0
		last := codegen.SourceLine{} // zero where the lines are the file's own
		codegen.PositionedStmts(fn.Body, func(s ast.Stmt) {
			at := codegen.SourceLine{}
			if i < len(stmts) && expressible(stmts[i]) {
				at = stmts[i]
			}
			i++
			if at.File == "" && last.File == "" {
				return
			}
			pos := fset.PositionFor(s.Pos(), false)
			begin, end := "/*line ", "*/"
			switch s.(type) {
			case *ast.CaseClause, *ast.LabeledStmt:
				begin, end = "//line ", "\n"
				pos.Offset, pos.Column = pos.Offset-(pos.Column-1), 1
				added++
			}
			upTo(pos.Offset)
			to := at
			switch at.File {
			case "":
				to = codegen.SourceLine{File: own, Line: pos.Line + added, Col: pos.Column}
			case last.File:
				to.File = "" // stands for the name of the last directive
			}
			// Column 0 of DWARF is the left edge of the line.
			fmt.Fprintf(&out, "%s%s:%d:%d%s", begin, to.File, to.Line, max(to.Col, 1), end)
			last = at
		})
		if i != len(stmts) {
			return nil, fmt.Errorf("function %s has %d statements, and source lines for %d", fn.Name.Name, i, len(stmts))
		}
		if last == (codegen.SourceLine{}) {
			continue
		}
		end := fset.PositionFor(fn.End(), false)
		upTo(end.Offset)
		added += 2 // with the empty line that gofmt would add
		fmt.Fprintf(&out, "\n\n//line %s:%d:1", own, end.Line+added+1)
	}
	upTo(len(src))
	return []byte(out.String()), nil
}

// expressible reports whether a line directive in a comment can have line: a
// name that is text of one line, which a raw string can hold too, and numbers
// the Go compiler takes (syntax.PosMax).
func expressible(line codegen.SourceLine) bool {
	const most = 1 << 30
	return line.File != "" && strconv.CanBackquote(line.File) && !strings.Contains(line.File, "*/") && line.Line <= most && line.Col <= most
}
