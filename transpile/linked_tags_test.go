package transpile_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// An instance catches what another one throws, once its tags are linked, by the
// tag: one of the same type that it does not have from the other is a different
// one. An exception that it does not know passes its catch_all and rethrow
// unchanged, and a trap is none.
func TestLinkedTags(t *testing.T) {
	t.Parallel()
	const pkg = `(module
  (tag $private (param i32))
  (tag $e (export "e") (param i32))
  (tag $wide (export "wide") (param i64 f32 v128 f64))
  (tag $none (export "none"))
  (memory (export "memory") 1)
  (func (export "throw") (param i32 i32) (result i32)
    (if (i32.eq (local.get 0) (i32.const 1)) (then (throw $e (local.get 1))))
    (if (i32.eq (local.get 0) (i32.const 2)) (then
      (throw $wide (i64.extend_i32_s (local.get 1)) (f32.const 1.5) (v128.const i64x2 3 -4) (f64.convert_i32_s (local.get 1)))))
    (if (i32.eq (local.get 0) (i32.const 3)) (then (throw $none)))
    (if (i32.eq (local.get 0) (i32.const 4)) (then (throw $private (local.get 1))))
    (if (i32.eq (local.get 0) (i32.const 5)) (then (unreachable)))
    (if (i32.eq (local.get 0) (i32.const 6)) (then (return (i32.load (i32.const 0x10000)))))
    (i32.add (local.get 1) (i32.const 1)))
  (func (export "w_1_2") (param i32 i32) (result i64) (throw $e (local.get 1))))`
	const other = `(module
  (type $call (func (param i32 i32) (result i32)))
  (import "env" "e" (tag $e (param i32)))
  (import "env" "throw" (func $throw (type $call)))
  (import "env" "alias" (tag $alias (param i32)))
  (import "env" "pair" (func $pair (param i32 i32) (result i32 i64)))
  (import "env" "none" (tag $none))
  (import "env" "alias" (tag $alias2 (param i32)))
  (tag $own (param i32))
  (export "again" (tag $e))
  (export "throwAgain" (func $throw))
  (table 2 funcref)
  (elem (i32.const 0) $throw $through)
  (memory (export "memory") 1)

  ;; 1000 is for $e, 2000 for $alias, 3000 for $own, -3 for $none, -1 for the rest
  (func $caught (export "caught") (param i32 i32) (result i32)
    (try (result i32) (do (call $throw (local.get 0) (local.get 1)))
      (catch $own (i32.add (i32.const 3000)))
      (catch $e (i32.add (i32.const 1000)))
      (catch $none (i32.const -3))
      (catch $alias (i32.add (i32.const 2000)))
      (catch_all (i32.const -1))))
  (func (export "caughtOfTable") (param i32 i32 i32) (result i32)
    (try (result i32) (do (call_indirect (type $call) (local.get 1) (local.get 2) (local.get 0)))
      (catch $e (i32.add (i32.const 1000)))))
  (func (export "caughtPair") (param i32 i32) (result i32)
    (try (result i32) (do (call $pair (local.get 0) (local.get 1)) (drop))
      (catch $e (i32.add (i32.const 1000)))))
  ;; what leaves $through is caught and raised again on the way
  (func $through (export "through") (param i32 i32) (result i32)
    (try (result i32) (do (call $throw (local.get 0) (local.get 1)))
      (catch_all
        (drop (call $caught (i32.const 1) (i32.const 5)))
        (drop (call $caught (i32.const 2) (i32.const 6)))
        (rethrow 0))))
  (func (export "tail") (param i32 i32) (result i32)
    (return_call $throw (local.get 0) (local.get 1)))

  ;; whether the first tag is the second one
  (func (export "throwsE") (param i32) (throw $e (local.get 0)))
  (func (export "aliasIsE") (result i32)
    (try (result i32) (do (throw $alias (i32.const 1))) (catch $e) (catch_all (i32.const 0))))
  (func (export "eIsAlias") (result i32)
    (try (result i32) (do (throw $e (i32.const 1))) (catch $alias2) (catch_all (i32.const 0))))
  (func (export "aliasIsAlias") (result i32)
    (try (result i32) (do (throw $alias2 (i32.const 1))) (catch $own (drop) (i32.const 2)) (catch $alias) (catch_all (i32.const 0)))))`
	const src = `package main

import (
	"errors"
	"fmt"

	"m64test/other"
	otherbase "m64test/other/base"
	"m64test/pkg"
	pkgbase "m64test/pkg/base"
)

type env struct{ call func(kind, n int32) int32 }

func (e env) Throw(m *otherbase.Module, kind, n int32) int32 { return e.call(kind, n) }
func (e env) Pair(m *otherbase.Module, kind, n int32) (int32, int64) {
	return e.call(kind, n), 1
}

// hostThrow is an exception that the host throws.
type hostThrow struct {
	tag      any
	operands []uint64
}

func (h hostThrow) WasmException() (any, []uint64) { return h.tag, h.operands }

func main() {
	a := pkg.New()
	names := map[any]string{nil: "nil", pkg.E(a): "e", pkg.Wide(a): "wide", pkg.None(a): "none"}
	show := func(r any) {
		if e, ok := r.(interface{ WasmException() (any, []uint64) }); ok {
			tag, operands := e.WasmException()
			fmt.Print(" ", names[tag], operands)
			return
		}
		fmt.Printf(" (%v)", r)
	}
	try := func(f func() int32) {
		defer func() {
			if r := recover(); r != nil {
				show(r)
			}
		}()
		fmt.Print(" ", f())
	}
	link := func() *otherbase.Module {
		return other.New(env{func(kind, n int32) int32 { return pkg.Throw(a, kind, n) }})
	}
	kinds := func(name string, m *otherbase.Module, f func(m *otherbase.Module, kind, n int32) int32) {
		fmt.Print(name)
		for kind := range int32(7) {
			try(func() int32 { return f(m, kind, 40+kind) })
		}
		fmt.Println()
	}

	b := link()
	kinds("not linked:", b, other.Caught)
	kinds("not linked, the import:", b, other.ThrowAgain)
	other.LinkTags(b, nil, nil, nil)
	kinds("own tags:", b, other.Caught)
	fmt.Println(other.AliasIsE(b), other.EIsAlias(b), other.AliasIsAlias(b), other.Again(b) == pkg.E(a))

	b = link()
	other.LinkTags(b, pkg.E(a), nil, pkg.None(a))
	kinds("caught:", b, other.Caught)
	kinds("of a table:", b, func(m *otherbase.Module, kind, n int32) int32 { return other.CaughtOfTable(m, 0, kind, n) })
	kinds("of a table, through:", b, func(m *otherbase.Module, kind, n int32) int32 { return other.CaughtOfTable(m, 1, kind, n) })
	kinds("of two results:", b, other.CaughtPair)
	kinds("through:", b, other.Through)
	kinds("tail:", b, other.Tail)
	kinds("the import:", b, other.ThrowAgain)
	try(func() int32 { other.ThrowsE(b, -1); return 0 })
	try(func() int32 { return other.Through(b, 2, 7) })
	fmt.Println()
	fmt.Println(other.AliasIsE(b), other.EIsAlias(b), other.AliasIsAlias(b), other.Again(b) == pkg.E(a))

	other.LinkTags(b, pkg.E(a), other.Again(b), nil)
	fmt.Println(other.AliasIsE(b), other.EIsAlias(b), other.AliasIsAlias(b))

	tag, pair := new(func(int32)), new(func(int32, int32))
	names[tag], names[pair] = "the host's", "the host's pair"
	c := other.New(env{func(kind, n int32) int32 { panic(hostThrow{tag, []uint64{uint64(n)}}) }})
	try(func() int32 { return other.Caught(c, 0, 1) })
	other.LinkTags(c, nil, nil, nil)
	try(func() int32 { return other.Caught(c, 0, 1) })
	try(func() int32 { return other.Through(c, 0, 1) })
	other.LinkTags(c, nil, tag, nil)
	try(func() int32 { return other.Caught(c, 0, 1) })
	operands := []uint64{1, 2} // which the host uses again for each exception
	c = other.New(env{func(kind, n int32) int32 {
		operands[0], operands[1] = operands[0]*100, operands[1]*100
		panic(hostThrow{pair, operands})
	}})
	other.LinkTags(c, nil, nil, nil)
	try(func() int32 { return other.Through(c, 0, 1) })
	fmt.Println()

	_, err := pkg.Inv_1_2(a, 0, 9)
	var e *pkgbase.Exception
	fmt.Println(err, errors.As(err, &e) && e.Tag == pkg.E(a), e.Operands)
}
`
	const want = `not linked: 41 e[41] wide[42 1069547520 3 18446744073709551612 4631107791820423168] none[] [44] (wasm: unreachable) (wasm: memory access out of bounds)
not linked, the import: 41 e[41] wide[42 1069547520 3 18446744073709551612 4631107791820423168] none[] [44] (wasm: unreachable) (wasm: memory access out of bounds)
own tags: 41 -1 -1 -1 -1 (wasm: unreachable) (wasm: memory access out of bounds)
0 0 1 false
caught: 41 1041 -1 -3 -1 (wasm: unreachable) (wasm: memory access out of bounds)
of a table: 41 1041 wide[42 1069547520 3 18446744073709551612 4631107791820423168] none[] [44] (wasm: unreachable) (wasm: memory access out of bounds)
of a table, through: 41 1041 wide[42 1069547520 3 18446744073709551612 4631107791820423168] none[] [44] (wasm: unreachable) (wasm: memory access out of bounds)
of two results: 41 1041 wide[42 1069547520 3 18446744073709551612 4631107791820423168] none[] [44] (wasm: unreachable) (wasm: memory access out of bounds)
through: 41 e[41] wide[42 1069547520 3 18446744073709551612 4631107791820423168] none[] [44] (wasm: unreachable) (wasm: memory access out of bounds)
tail: 41 e[41] wide[42 1069547520 3 18446744073709551612 4631107791820423168] none[] [44] (wasm: unreachable) (wasm: memory access out of bounds)
the import: 41 e[41] wide[42 1069547520 3 18446744073709551612 4631107791820423168] none[] [44] (wasm: unreachable) (wasm: memory access out of bounds)
 e[4294967295] wide[7 1069547520 3 18446744073709551612 4619567317775286272]
0 0 1 true
1 1 1
 the host's[1] -1 the host's[1] 2001 the host's pair[100 200]
wasm trap: wasm: uncaught exception true [9]`
	requireOfLinkedModules(t, testfixture.WasmOf(t, pkg), testfixture.WasmOf(t, other), src, want, transpile.Options{BulkExportPrefix: "w_"})
}

// An instance whose tags are linked catches what a function of another one throws
// that it finds in a table, or that it calls after a fork. One whose module only
// exports a tag catches its own exception that comes back through others.
func TestLinkedTagsOfTablesAndForks(t *testing.T) {
	t.Parallel()
	const pkg = `(module
  (import "env" "again" (func $again (param i32)))
  (tag $e (export "e") (param i32))
  (table (export "table") 2 funcref)
  (elem (i32.const 0) $throw $quiet)
  (func $throw (export "throw") (param i32) (throw $e (local.get 0)))
  (func $quiet (param i32))
  (func (export "back") (param i32) (result i32)
    (try (result i32) (do (call $again (local.get 0)) (i32.const 0)) (catch $e))))`
	const other = `(module
  (import "wasip1_posix_extension" "proc_fork" (func $fork (param i32) (result i32)))
  (import "wasip1_posix_extension" "proc_wait" (func $wait (param i32 i32 i32) (result i32)))
  (import "env" "e" (tag $e (param i32)))
  (import "env" "table" (table 2 funcref))
  (import "env" "throw" (func $throw (param i32)))
  (memory (export "memory") 1)
  (func (export "call") (param i32 i32) (result i32)
    (try (result i32) (do (call_indirect (param i32) (local.get 1) (local.get 0)) (i32.const 0))
      (catch $e (i32.add (i32.const 1000)))
      (catch_all (i32.const -1))))
  (func (export "LinkTags") (result i32)
    (drop (call $fork (i32.const 8)))
    (drop (call $wait (i32.load (i32.const 8)) (i32.const 0) (i32.const 12)))
    (i32.load (i32.const 12)))
  (func (export "__wasip1_posix_extension_fork_child") (result i32)
    (i32.add
      (try (result i32) (do (call $throw (i32.const 1)) (i32.const 9)) (catch $e) (catch_all (i32.const 2)))
      (try (result i32) (do (call_indirect (param i32) (i32.const 16) (i32.const 0)) (i32.const 9)) (catch $e) (catch_all (i32.const 32))))))`
	const src = `package main

import (
	"fmt"

	"m64test/other"
	otherbase "m64test/other/base"
	"m64test/pkg"
	pkgbase "m64test/pkg/base"
)

type again struct{}

func (again) Again(m *pkgbase.Module, n int32) { pkg.Throw(m, n) }

type table = struct {
	Elems []any
	Max   uint32
}

type env struct{ a *pkgbase.Module }

func (e env) Table(m *otherbase.Module) *table   { return pkg.Table(e.a) }
func (e env) Throw(m *otherbase.Module, n int32) { pkg.Throw(e.a, n) }

func main() {
	a := pkg.New(again{})
	b := other.NewWithWASI(otherbase.NewWASI(otherbase.WASIConfig{Fork: otherbase.CopyForker}), env{a})
	fmt.Println(pkg.Back(a, 7), other.Call(b, 1, 5), other.LinkTags_2(b))
	func() {
		defer func() { fmt.Println(recover()) }()
		other.Call(b, 0, 5)
	}()
	for _, tag := range []*func(int32){nil, pkg.E(a)} {
		other.LinkTags(b, tag)
		fmt.Println(other.Call(b, 0, 5), other.Call(b, 1, 5), other.LinkTags_2(b))
	}
}
`
	// The status of a process that exits with n is n<<8, and 6 that of one that
	// SIGABRT ended.
	const want = `7 0 6
wasm: uncaught exception
-1 0 8704
1005 0 4352`
	requireOfLinkedModules(t, testfixture.WasmOf(t, pkg), testfixture.WasmOf(t, other), src, want, transpile.Options{})
}

// An exception of an imported function that is the entry of a fork or of a
// thread ends it, as one of a function of the module does.
func TestExceptionsOfImportedEntries(t *testing.T) {
	bin := testfixture.WasmOf(t, `(module
  (import "wasi" "thread-spawn" (func $spawn (param i32) (result i32)))
  (import "wasip1_posix_extension" "proc_fork" (func $fork (param i32) (result i32)))
  (import "wasip1_posix_extension" "proc_wait" (func $wait (param i32 i32 i32) (result i32)))
  (import "env" "e" (tag $e))
  (import "env" "start" (func $start (param i32 i32)))
  (import "env" "child" (func $child (result i32)))
  (memory (export "memory") 1 1 shared)
  (export "wasi_thread_start" (func $start))
  (export "__wasip1_posix_extension_fork_child" (func $child))
  (func (export "forks") (result i32)
    (try (result i32)
      (do
        (drop (call $fork (i32.const 8)))
        (drop (call $wait (i32.load (i32.const 8)) (i32.const 0) (i32.const 12)))
        (i32.load (i32.const 12)))
      (catch $e (i32.const -1))))
  (func (export "run")
    (drop (call $spawn (i32.const 0)))
    (drop (memory.atomic.wait32 (i32.const 128) (i32.const 0) (i64.const -1)))))`)
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

type env struct{}

func (env) Start(*base.Module, int32, int32) { panic(&base.Exception{Tag: new(func())}) }
func (env) Child(*base.Module) int32         { panic(&base.Exception{Tag: new(func())}) }

func main() {
	m := pkg.NewWithWASI(base.NewWASI(base.WASIConfig{Fork: base.CopyForker}), env{})
	pkg.LinkTags(m, nil)
	fmt.Println("status", pkg.Forks(m))
	pkg.Run(m)
}
`
	forEachLayout(t, bin, src, func(t *testing.T, dir string) {
		cmd := exec.Command("go", "run", ".")
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		// 6 is the wait status of a child that SIGABRT ended.
		if err == nil || !strings.HasPrefix(string(out), "status 6\n") || !strings.Contains(string(out), "trapped:\n   wasm: uncaught exception\n") {
			t.Errorf("%v\n%s", err, out)
		}
	})
}

// The assembly of a function with vectors throws and catches exceptions of
// others as the Go code does, with the index of each tag that the module has
// when it runs.
func TestLinkedTagsInVectorAssembly(t *testing.T) {
	// The name of $second would be that of a function that LinkTags calls.
	single, multi := requireSameAsPure(t, testfixture.WasmOf(t, `(module
  (import "take" "first" (tag $first (param v128 i32)))
  (import "take" "fromOthers" (tag $second (param v128 i32)))
  (import "take" "call" (func $call (param i32 v128) (result v128)))
  (memory 1)
  (func (export "vectors") (param $kind i32) (param $v v128) (result v128)
    (local.set $v (i32x4.add (local.get $v) (v128.load (i32.const 16))))
    (try
      (do
        (local.set $v (i32x4.mul (local.get $v) (call $call (local.get $kind) (local.get $v))))
        (if (i32.eq (local.get $kind) (i32.const 1)) (then (throw $second (local.get $v) (i32.const 5)))))
      (catch $first
        (i32x4.splat) (i32x4.add) (local.set $v (i32x4.add (local.get $v))))
      (catch_all (local.set $v (i32x4.neg (local.get $v)))))
    (v128.xor (local.get $v) (v128.load (i32.const 32)))))`), transpile.Options{}, `package main

import (
	"fmt"

	"prog/pkg"
)

type tag = *func([2]uint64, int32)

type exception struct {
	tag      tag
	operands []uint64
}

func (e exception) WasmException() (any, []uint64) { return e.tag, e.operands }

type host[M any] struct{ tags [2]tag }

func (h *host[M]) Call(_ M, kind int32, v [2]uint64) [2]uint64 {
	if kind > 1 {
		panic(exception{h.tags[kind-2], []uint64{v[1], v[0], uint64(kind)}})
	}
	return v
}

// newHost infers the type of the module, whose package depends on the output.
func newHost[I, M any](func(I) M) *host[M] { return new(host[M]) }

func main() {
	h := newHost(pkg.New)
	h.tags = [2]tag{new(func([2]uint64, int32)), new(func([2]uint64, int32))}
	m := pkg.New(h)
	for _, tags := range [][2]tag{{}, h.tags, {h.tags[0], h.tags[0]}} {
		$CALL{LinkTags}(tags[0], tags[1])
		for kind := range int32(4) {
			fmt.Println($CALL{Vectors}(kind, [2]uint64{1<<33 + 3, 5}))
		}
	}
}
`)
	requireVectorAsm(t, 1, single, multi)
}

// A reference to an exception that an instance makes is one for the others, with
// the tag and the operands.
func TestReferencesToExceptionsOfOthers(t *testing.T) {
	t.Parallel()
	const src = `package main

import (
	"fmt"

	"m64test/other"
	otherbase "m64test/other/base"
	"m64test/pkg"
	pkgbase "m64test/pkg/base"
)

type env struct{ call func(n int32) }

func (e env) Call(m *pkgbase.Module, n int32) { e.call(n) }

type env2 struct{ call func(n int32) }

func (e env2) Call(m *otherbase.Module, n int32) { e.call(n) }

func try(f func()) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Println("trap:", r)
		}
	}()
	f()
}

func main() {
	var b *otherbase.Module
	calls := []func(n int32){
		func(n int32) { other.Throw(b, n) },
		func(n int32) { other.ThrowOwn(b, n) },
		func(n int32) {},
	}
	a := pkg.New(env{func(n int32) { calls[n](10 + n) }})
	b = other.New(env2{func(n int32) { pkg.ThrowOwn(a, n) }})
	tag := new(func(int32))
	pkg.LinkTags(a, tag)
	other.LinkTags(b, tag)

	ofTag, ofB, none, ofA := pkg.RefOf(a, 0), pkg.RefOf(a, 1), pkg.RefOf(a, 2), other.RefOf(b, 5)
	fmt.Println(none == nil, pkg.Value(a, ofTag), other.Value(b, ofTag), pkg.Value(a, ofB), other.Value(b, ofB), pkg.Value(a, ofA), other.Value(b, ofA))
	try(func() { pkg.Raise(a, ofB) })
	try(func() { pkg.Raise(a, nil) })
}
`
	const want = `true 1010 1010 1 2011 2005 1
trap: wasm: uncaught exception
trap: wasm: null exception reference`
	bin := tryTableModule(t, "eh_linked_tags")
	requireOfLinkedModules(t, bin, bin, src, want, transpile.Options{})
}
