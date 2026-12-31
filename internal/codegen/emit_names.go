package codegen

import (
	"go/ast"
	"go/token"
	"go/types"
	"sort"
)

// shortenNames gives the local variables and the labels of fd the shortest
// names that are free, the most used first. The emitters name a variable
// after the SSA value or the role it holds (v<value id>, __steps, mBase)
// and a label after its block (L<block id>), so a large function spells
// ids in the thousands at every use, although it holds far fewer names;
// these names were a fifth of the generated source.
//
// The parameters and results keep their names: the declarations of the
// assembly bodies of the same functions spell them. The renaming is a
// bijection onto names that nothing else in fd spells, so every
// identifier keeps the object it denotes, and gc compiles the same
// instructions (only the frame offsets of spilled variables can move: gc
// orders stack slots of one size by name). The result depends only on fd and
// on reserved, names that no local may get.
func shortenNames(fd *ast.FuncDecl, reserved ...string) {
	if fd.Body == nil {
		return
	}
	renameLocals(fd, reserved)
	renameLabels(fd)
}

// renameLocals renames the variables and constants declared at the top
// level of fd's body (by `var`, `const` or `:=`). A name is left as it is
// when the renaming could change what one of its identifiers denotes: when
// it is a parameter or a result (a `:=` in the body assigns to it rather
// than declaring it), when a nested scope (a block, a function literal's
// parameters, a statement's header) declares it again, when an identifier
// of it comes before its declaration (and so denotes something outside the
// function), or when it is the key of a composite literal, which may be a
// struct field instead of the variable. Local types keep their names: an
// embedded field is named after its type, and a selector of that field
// would not follow the renaming.
func renameLocals(fd *ast.FuncDecl, reserved []string) {
	var order []string // in order of declaration
	top := map[string]bool{}
	topIDs := map[*ast.Ident]bool{} // the identifiers of those declarations
	excluded := map[string]bool{}
	for _, fl := range []*ast.FieldList{fd.Recv, fd.Type.Params, fd.Type.Results} {
		if fl == nil {
			continue
		}
		for _, f := range fl.List {
			for _, id := range f.Names {
				excluded[id.Name] = true
			}
		}
	}
	for _, st := range fd.Body.List {
		names := topLevelDecls(st)
		// The statement's own identifiers, other than the names it
		// declares, come before the declaration: `x := x` reads an outer x.
		declaring := map[*ast.Ident]bool{}
		for _, id := range names {
			declaring[id] = true
		}
		inspectVarIdents(st, func(id *ast.Ident) {
			if !declaring[id] && !top[id.Name] {
				excluded[id.Name] = true
			}
		})
		for _, id := range names {
			topIDs[id] = true
			if id.Name != "_" && !top[id.Name] {
				top[id.Name] = true
				order = append(order, id.Name)
			}
		}
	}
	// Every other declaration in the body, which a nested scope holds.
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		var ids []*ast.Ident
		switch x := n.(type) {
		case *ast.ValueSpec:
			ids = x.Names
		case *ast.TypeSpec:
			ids = []*ast.Ident{x.Name}
		case *ast.AssignStmt:
			if x.Tok == token.DEFINE {
				for _, l := range x.Lhs {
					if id, ok := l.(*ast.Ident); ok {
						ids = append(ids, id)
					}
				}
			}
		case *ast.RangeStmt:
			if x.Tok == token.DEFINE {
				for _, e := range []ast.Expr{x.Key, x.Value} {
					if id, ok := e.(*ast.Ident); ok {
						ids = append(ids, id)
					}
				}
			}
		case *ast.Field:
			ids = x.Names
		case *ast.KeyValueExpr:
			if id, ok := x.Key.(*ast.Ident); ok {
				ids = []*ast.Ident{id}
			}
		}
		for _, id := range ids {
			if !topIDs[id] {
				excluded[id.Name] = true
			}
		}
		return true
	})

	uses := map[string]int{}
	var idents []*ast.Ident
	inspectVarIdents(fd.Body, func(id *ast.Ident) {
		if top[id.Name] && !excluded[id.Name] {
			uses[id.Name]++
			idents = append(idents, id)
		}
	})
	var names []string
	for _, n := range order {
		if !excluded[n] {
			names = append(names, n)
		}
	}
	// Every name fd spells, except those being renamed, is taken.
	taken := map[string]bool{}
	for _, n := range reserved {
		taken[n] = true
	}
	ast.Inspect(fd, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && (!top[id.Name] || excluded[id.Name]) {
			taken[id.Name] = true
		}
		return true
	})
	applyNames(names, uses, idents, taken)
}

// renameLabels renames every label of fd. Labels have a namespace of their
// own, which the renaming covers whole.
func renameLabels(fd *ast.FuncDecl) {
	uses := map[string]int{}
	var order []string
	var idents []*ast.Ident
	add := func(id *ast.Ident) {
		if uses[id.Name] == 0 {
			order = append(order, id.Name)
		}
		uses[id.Name]++
		idents = append(idents, id)
	}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.LabeledStmt:
			add(x.Label)
		case *ast.BranchStmt:
			if x.Label != nil {
				add(x.Label)
			}
		}
		return true
	})
	applyNames(order, uses, idents, nil)
}

// applyNames gives names, ordered by uses (most first, then in their
// order), the shortest names not taken, and renames idents accordingly.
func applyNames(names []string, uses map[string]int, idents []*ast.Ident, taken map[string]bool) {
	if len(names) == 0 {
		return
	}
	sort.SliceStable(names, func(i, j int) bool { return uses[names[i]] > uses[names[j]] })
	to := make(map[string]string, len(names))
	k := 0
	for _, n := range names {
		for {
			s := shortName(k)
			k++
			if !taken[s] && !token.IsKeyword(s) && types.Universe.Lookup(s) == nil {
				to[n] = s
				break
			}
		}
	}
	// Decide every identifier before renaming any: an identifier the
	// emitters placed twice in the tree is visited twice.
	renamed := make(map[*ast.Ident]string, len(idents))
	for _, id := range idents {
		if _, ok := renamed[id]; !ok {
			renamed[id] = to[id.Name]
		}
	}
	for id, s := range renamed {
		id.Name = s
	}
}

const (
	shortNameFirst = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	shortNameRest  = shortNameFirst + "0123456789"
)

// shortName is the k-th identifier in order of length, then of its
// letters: a..Z, then aa..Z9, and so on.
func shortName(k int) string {
	n, width := len(shortNameFirst), 1
	for k >= n {
		k -= n
		n *= len(shortNameRest)
		width++
	}
	b := make([]byte, width)
	for i := width - 1; i > 0; i-- {
		b[i] = shortNameRest[k%len(shortNameRest)]
		k /= len(shortNameRest)
	}
	b[0] = shortNameFirst[k]
	return string(b)
}

// topLevelDecls returns the identifiers of the variables and constants st
// declares in the scope it stands in: the names of a `var` or `const`
// declaration and the left side of a `:=`.
func topLevelDecls(st ast.Stmt) []*ast.Ident {
	var out []*ast.Ident
	switch x := st.(type) {
	case *ast.DeclStmt:
		g, ok := x.Decl.(*ast.GenDecl)
		if !ok {
			break
		}
		for _, s := range g.Specs {
			if s, ok := s.(*ast.ValueSpec); ok {
				out = append(out, s.Names...)
			}
		}
	case *ast.AssignStmt:
		if x.Tok == token.DEFINE {
			for _, l := range x.Lhs {
				if id, ok := l.(*ast.Ident); ok {
					out = append(out, id)
				}
			}
		}
	case *ast.LabeledStmt:
		return topLevelDecls(x.Stmt)
	}
	return out
}

// inspectVarIdents calls f on every identifier under n that can denote a
// variable: all of them except a selector's field, a label, and a field
// name in a type.
func inspectVarIdents(n ast.Node, f func(*ast.Ident)) {
	skip := map[*ast.Ident]bool{}
	ast.Inspect(n, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			skip[x.Sel] = true
		case *ast.LabeledStmt:
			skip[x.Label] = true
		case *ast.BranchStmt:
			if x.Label != nil {
				skip[x.Label] = true
			}
		case *ast.Ident:
			if !skip[x] {
				f(x)
			}
		}
		return true
	})
}
