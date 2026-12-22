package codegen

import (
	"go/ast"
	"go/token"
)

// compactVarDecls rewrites the declarations the emitters put at the top
// level of a function body, one variable at a time,
//
//	var v1 int64
//	_ = v1
//	var v2 int64
//	_ = v2
//
// into one declaration per type and a blank use of only the variables that
// nothing reads:
//
//	var v1, v2 int64
//
// A large function declares tens of thousands of variables, and their
// declarations were a tenth of the generated source. A blank use exists to
// keep a variable that is only written (or not used at all) legal, so a
// variable that is read needs none.
//
// Each run of consecutive declarations and blank uses is rewritten where it
// stands; the declarations keep their order within a type. Any other blank
// use at the top level, such as `_ = mBase` after `mBase := m.M`, is
// dropped when something else reads its variable.
func compactVarDecls(body *ast.BlockStmt) {
	reads := identReads(body)
	var out []ast.Stmt
	for i := 0; i < len(body.List); {
		if _, _, ok := plainVarDecl(body.List[i]); !ok {
			// A blank use of a variable that something else reads
			// (`_ = mBase` where the body loads through mBase) keeps
			// nothing legal that is not legal already.
			if name, ok := blankUse(body.List[i]); !ok || reads[name] == 0 {
				out = append(out, body.List[i])
			}
			i++
			continue
		}
		// The run: declarations, and the blank uses of what it declares.
		var (
			types    []ast.Expr // in order of first appearance
			names    = map[string][]string{}
			declared = map[string]bool{}
			blank    []string
		)
		j := i
		for ; j < len(body.List); j++ {
			if name, typ, ok := plainVarDecl(body.List[j]); ok {
				key := typeKey(typ)
				if _, seen := names[key]; !seen {
					types = append(types, typ)
				}
				names[key] = append(names[key], name)
				declared[name] = true
				continue
			}
			if name, ok := blankUse(body.List[j]); ok && declared[name] {
				continue
			}
			break
		}
		for _, typ := range types {
			list := names[typeKey(typ)]
			for _, chunk := range nameChunks(list) {
				spec := &ast.ValueSpec{Type: typ}
				for _, n := range chunk {
					spec.Names = append(spec.Names, newID(n))
					if reads[n] == 0 {
						blank = append(blank, n)
					}
				}
				out = append(out, &ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{spec}}})
			}
		}
		for _, chunk := range nameChunks(blank) {
			st := &ast.AssignStmt{Tok: token.ASSIGN}
			for _, n := range chunk {
				st.Lhs = append(st.Lhs, newID("_"))
				st.Rhs = append(st.Rhs, newID(n))
			}
			out = append(out, st)
		}
		i = j
	}
	body.List = out
}

// declNamesPerLine is how many names one rewritten declaration or blank
// use holds; it only keeps the lines of the source to a readable length.
const declNamesPerLine = 16

// nameChunks cuts names into lists of declNamesPerLine.
func nameChunks(names []string) [][]string {
	var out [][]string
	for len(names) > declNamesPerLine {
		out = append(out, names[:declNamesPerLine])
		names = names[declNamesPerLine:]
	}
	if len(names) > 0 {
		out = append(out, names)
	}
	return out
}

// plainVarDecl reports whether st is `var name T`, with one name, no value
// and a type typeKey names, and returns the name and T.
func plainVarDecl(st ast.Stmt) (string, ast.Expr, bool) {
	d, ok := st.(*ast.DeclStmt)
	if !ok {
		return "", nil, false
	}
	g, ok := d.Decl.(*ast.GenDecl)
	if !ok || g.Tok != token.VAR || len(g.Specs) != 1 {
		return "", nil, false
	}
	spec, ok := g.Specs[0].(*ast.ValueSpec)
	if !ok || len(spec.Names) != 1 || len(spec.Values) != 0 || spec.Type == nil || typeKey(spec.Type) == "" {
		return "", nil, false
	}
	return spec.Names[0].Name, spec.Type, true
}

// blankUse reports whether st is `_ = name` and returns the name.
func blankUse(st ast.Stmt) (string, bool) {
	a, ok := st.(*ast.AssignStmt)
	if !ok || a.Tok != token.ASSIGN || len(a.Lhs) != 1 || len(a.Rhs) != 1 {
		return "", false
	}
	if l, ok := a.Lhs[0].(*ast.Ident); !ok || l.Name != "_" {
		return "", false
	}
	r, ok := a.Rhs[0].(*ast.Ident)
	if !ok {
		return "", false
	}
	return r.Name, true
}

// typeKey names the type of a declaration, which the emitters build from
// identifiers and arrays of them with a literal length (goTypeForSSAType);
// a pointer to or a selection from such a type has a key too.
func typeKey(typ ast.Expr) string {
	switch t := typ.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.ArrayType:
		lit, ok := t.Len.(*ast.BasicLit)
		elt := typeKey(t.Elt)
		if !ok || elt == "" {
			return ""
		}
		return "[" + lit.Value + "]" + elt
	case *ast.StarExpr:
		if x := typeKey(t.X); x != "" {
			return "*" + x
		}
	case *ast.SelectorExpr:
		if x := typeKey(t.X); x != "" {
			return x + "." + t.Sel.Name
		}
	}
	// A type of any other form has no key: its declaration is left as it
	// is (plainVarDecl).
	return ""
}

// identReads counts, by name, the identifiers of body that read a
// variable as gc's "declared and not used" rule counts a use: every
// identifier except the name a declaration introduces, the plain left side
// of an assignment (of any operator), the operand of ++ and --, a label, a
// selector's field, a parameter's or result's name in a function type, and
// the operand of a blank use `_ = name`, which is the statement
// compactVarDecls decides on. It takes the bodies the emitters build, in
// which no nested scope declares a name again: a body that shadowed a
// variable would have the inner one's uses counted for the outer.
func identReads(body *ast.BlockStmt) map[string]int {
	reads := map[string]int{}
	skip := map[*ast.Ident]bool{}
	mark := func(e ast.Expr) {
		if id, ok := e.(*ast.Ident); ok {
			skip[id] = true
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ValueSpec:
			for _, id := range x.Names {
				skip[id] = true
			}
		case *ast.AssignStmt:
			for _, l := range x.Lhs {
				mark(l)
			}
			if _, ok := blankUse(x); ok {
				mark(x.Rhs[0])
			}
		case *ast.IncDecStmt:
			mark(x.X)
		case *ast.LabeledStmt:
			skip[x.Label] = true
		case *ast.BranchStmt:
			if x.Label != nil {
				skip[x.Label] = true
			}
		case *ast.SelectorExpr:
			skip[x.Sel] = true
		case *ast.KeyValueExpr:
			mark(x.Key)
		case *ast.Field:
			for _, id := range x.Names {
				skip[id] = true
			}
		case *ast.Ident:
			if !skip[x] {
				reads[x.Name]++
			}
		}
		return true
	})
	return reads
}

// flattenElse rewrites, throughout body,
//
//	if c {
//		...
//		goto L1
//	} else {
//		...
//		goto L2
//	}
//
// into the same statements without the else,
//
//	if c {
//		...
//		goto L1
//	}
//	...
//	goto L2
//
// where the first arm always leaves (it ends in a goto, break, continue or
// return), so that what follows the statement runs exactly when the else
// arm did. The emitters end every block's arms this way, and the else and
// its braces were a line in ten of the goto form. An else arm that declares
// a name or holds a label keeps its block: out of it, the name would reach
// the statements after, and a goto may not jump over a declaration. So does
// the else arm of a statement with an init, whose names it may use.
func flattenElse(body *ast.BlockStmt) {
	body.List = flattenElseList(body.List)
}

func flattenElseList(list []ast.Stmt) []ast.Stmt {
	out := make([]ast.Stmt, 0, len(list))
	for _, st := range list {
		flattenElseIn(st)
		ifs, ok := st.(*ast.IfStmt)
		if !ok {
			out = append(out, st)
			continue
		}
		els, ok := ifs.Else.(*ast.BlockStmt)
		if !ok || ifs.Init != nil || !leavesAlways(ifs.Body) || !movableOutOfBlock(els.List) {
			out = append(out, st)
			continue
		}
		ifs.Else = nil
		out = append(out, ifs)
		out = append(out, els.List...)
	}
	return out
}

// flattenElseIn applies flattenElseList to the statement lists inside st.
func flattenElseIn(st ast.Stmt) {
	switch x := st.(type) {
	case *ast.BlockStmt:
		x.List = flattenElseList(x.List)
	case *ast.IfStmt:
		x.Body.List = flattenElseList(x.Body.List)
		if x.Else != nil {
			flattenElseIn(x.Else)
		}
	case *ast.ForStmt:
		x.Body.List = flattenElseList(x.Body.List)
	case *ast.LabeledStmt:
		flattenElseIn(x.Stmt)
	case *ast.SwitchStmt:
		for _, c := range x.Body.List {
			if cc, ok := c.(*ast.CaseClause); ok {
				cc.Body = flattenElseList(cc.Body)
			}
		}
	}
}

// leavesAlways reports whether b ends in a statement that never falls out
// of it: a goto, break, continue or return.
func leavesAlways(b *ast.BlockStmt) bool {
	if len(b.List) == 0 {
		return false
	}
	switch last := b.List[len(b.List)-1].(type) {
	case *ast.BranchStmt:
		return last.Tok == token.GOTO || last.Tok == token.BREAK || last.Tok == token.CONTINUE
	case *ast.ReturnStmt:
		return true
	}
	return false
}

// movableOutOfBlock reports whether list declares no name and holds no
// label at its own level.
func movableOutOfBlock(list []ast.Stmt) bool {
	for _, st := range list {
		switch x := st.(type) {
		case *ast.DeclStmt, *ast.LabeledStmt:
			return false
		case *ast.AssignStmt:
			if x.Tok == token.DEFINE {
				return false
			}
		}
	}
	return true
}
