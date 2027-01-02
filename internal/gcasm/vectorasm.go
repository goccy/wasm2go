package gcasm

import (
	"go/ast"
	"strconv"
	"strings"

	"github.com/goccy/wasm2go/internal/asmhost"
	"github.com/goccy/wasm2go/internal/vecasm"
)

// vectorAsm is what Config.VectorAsm has for an architecture, and who calls it.
type vectorAsm struct {
	arch  archSpec
	funcs map[uint32]*vecasm.Func
	// overrides has the functions, by name, that the module's project has a body of
	// for the architecture.
	overrides map[string]*AsmOverride
	// called has the functions that one of funcs calls, and so gives the arguments in
	// registers, too, if it is one itself.
	called map[uint32]bool
	// entries has the functions, by name, that something else calls, which gives the
	// arguments on the stack alone: Go code, or assembly made from it.
	entries map[string]bool
}

// newVectorAsm returns the assembly for arch. fns has the compiler's listing of the
// Go bodies by package, owner the packages of the functions of the module, and named
// is what namedFuncs collects.
func newVectorAsm(arch archSpec, funcs map[uint32]*vecasm.Func, overrides map[string]*AsmOverride, fns map[string][]*Fn, owner map[string]string, named map[string][]string) (*vectorAsm, error) {
	v := &vectorAsm{arch: arch, funcs: funcs, overrides: overrides, called: map[uint32]bool{}, entries: map[string]bool{}}
	if len(funcs) == 0 {
		return v, nil
	}
	for _, f := range funcs {
		for _, c := range f.Calls() {
			v.called[c.Index] = true
		}
	}
	alone := map[string]bool{}
	for name, pkg := range owner {
		idx, err := funcIndex(name)
		if err != nil {
			return nil, err
		}
		if !v.alone(idx, name) {
			continue
		}
		alone[name] = true
		for _, c := range funcs[idx].Calls() {
			if !v.inRegisters(pkg, owner[c.Name], c) {
				v.entries[c.Name] = true
			}
		}
	}
	for by, names := range named {
		if !alone[by] {
			for _, name := range names {
				v.entries[name] = true
			}
		}
	}
	// What the compiler has inlined may call others.
	for _, pfns := range fns {
		for _, f := range pfns {
			if alone[f.Name[strings.LastIndex(f.Name, ".")+1:]] {
				continue
			}
			for _, in := range f.Insns {
				if m := callRe.FindStringSubmatch(in.Text); m != nil {
					v.entries[m[1][strings.LastIndex(m[1], ".")+1:]] = true
				}
			}
		}
	}
	return v, nil
}

// funcIndex returns the index of a function of the module by its name, which
// fnSymRe matches.
func funcIndex(name string) (uint32, error) {
	idx, err := strconv.ParseUint(fnSymRe.FindStringSubmatch(name)[1], 10, 32)
	return uint32(idx), err
}

// alone reports whether the function with the index idx has no body but that of
// v.funcs.
func (v *vectorAsm) alone(idx uint32, name string) bool {
	return v.funcs[idx] != nil && v.overrides[name] == nil && v.arch.simdVar == ""
}

// inner reports whether only functions of v.funcs call the one with the index idx,
// and do so by the name of its body. It needs no other name then, no declaration in
// Go, and no map of its arguments for the garbage collector: the only pointer that
// it gets is the instance, which the function that Go has called holds, too.
func (v *vectorAsm) inner(idx uint32, name string) bool {
	return v.alone(idx, name) && v.called[idx] && !v.entries[name]
}

// alwaysUsed reports whether f, one of v.funcs, is also used if a CPU without the
// feature runs the Go body. Then Go calls both the stub and that body through a
// wrapper of the compiler, so there are two of them that do not test the stack.
func (v *vectorAsm) alwaysUsed(f *vecasm.Func) bool {
	return v.arch.simdVar == "" || f.ArgBytes() <= vecasm.MaxArgs/2
}

// inRegisters reports whether the assembly of a function of the package from
// calls c, of the package owner, with the arguments in registers.
func (v *vectorAsm) inRegisters(from, owner string, c vecasm.Callee) bool {
	callee := v.funcs[c.Index]
	return callee != nil && v.overrides[c.Name] == nil && v.alwaysUsed(callee) && (owner == from || asmhost.Plan9AsmPathSafe(owner))
}

// namedFuncs adds to named the functions of the module that f, a Go file of the
// output, names: by the function that does in its body, if f has the Go bodies that
// assembly takes the place of, and otherwise by "".
func namedFuncs(f *ast.File, goBodies bool, named map[string][]string) {
	for _, d := range f.Decls {
		by, in := "", ast.Node(d)
		if fn, ok := d.(*ast.FuncDecl); ok && goBodies && fnSymRe.MatchString(fn.Name.Name) {
			if fn.Body == nil {
				continue // the alias of a function of another package
			}
			by, in = fn.Name.Name, fn.Body
		}
		ast.Inspect(in, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && fnSymRe.MatchString(id.Name) {
				named[by] = append(named[by], id.Name)
			}
			return true
		})
	}
}
