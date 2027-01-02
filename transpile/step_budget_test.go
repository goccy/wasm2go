package transpile_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// stepBudgetMain drives the step budget of cg_step_budget: it prints one
// line per property, "ok" or what went wrong.
const stepBudgetMain = `package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"time"

	"m64test/pkg"
)

// host's tick reads the steps from inside a call, and at one tick sets
// a limit from there.
type host struct {
	m       *pkg.Module
	seen    []uint64
	limitAt int32
}

func (h *host) Tick(_ *pkg.Module, i int32) {
	h.seen = append(h.seen, h.m.Steps())
	if i == h.limitAt {
		h.m.SetStepLimit(10)
	}
}

// stopped runs f and returns what it panicked with, nil if it returned.
func stopped(f func()) (r any) {
	defer func() { r = recover() }()
	f()
	return nil
}

func steps(m *pkg.Module, f func()) uint64 {
	before := m.Steps()
	f()
	return m.Steps() - before
}

func main() {
	h := &host{limitAt: -1}
	m := pkg.New(h)
	h.m = m

	// A pass of a loop is a step, so twice the passes are twice the
	// steps, and the same call takes the same steps.
	a := steps(m, func() { m.Count(1000) })
	b := steps(m, func() { m.Count(2000) })
	c := steps(m, func() { m.Count(2000) })
	if b-a == 1000 && b == c {
		fmt.Println("loop ok")
	} else {
		fmt.Println("loop:", a, b, c)
	}
	// Nested loops count the passes of both.
	n1 := steps(m, func() { m.Nested(10, 10) })
	n2 := steps(m, func() { m.Nested(10, 20) })
	if n2-n1 == 100 {
		fmt.Println("nested ok")
	} else {
		fmt.Println("nested:", n1, n2)
	}

	// A limit stops the code where it would take the step past it, and
	// exactly that many steps are taken.
	m.SetStepLimit(500)
	before := m.Steps()
	r := stopped(func() { m.Spin() })
	if err, ok := r.(error); ok && errors.Is(err, pkg.ErrStepLimit) && m.Steps()-before == 500 {
		fmt.Println("limit ok")
	} else {
		fmt.Println("limit:", r, m.Steps()-before)
	}
	// A limit larger than a slice too.
	m.SetStepLimit(200000)
	before = m.Steps()
	r = stopped(func() { m.Spin() })
	if err, ok := r.(error); ok && errors.Is(err, pkg.ErrStepLimit) && m.Steps()-before == 200000 {
		fmt.Println("long limit ok")
	} else {
		fmt.Println("long limit:", r, m.Steps()-before)
	}
	// Code within the limit runs; without a limit it runs on.
	m.SetStepLimit(5000)
	if m.Count(100) == 100 {
		fmt.Println("within ok")
	}
	m.SetStepLimit(math.MaxUint64)
	fmt.Println("largest limit:", stopped(func() { m.Count(200000) }))
	m.SetStepLimit(0)

	// Recursion without a loop is stopped too.
	m.SetStepLimit(10000)
	r = stopped(func() { m.Down(1 << 30) })
	if err, ok := r.(error); ok && errors.Is(err, pkg.ErrStepLimit) {
		fmt.Println("recursion ok")
	} else {
		fmt.Println("recursion:", r)
	}
	m.SetStepLimit(0)
	if m.Down(100) == 100 {
		fmt.Println("recursion within ok")
	}

	// The end of a context, which calls Interrupt from another goroutine,
	// stops an endless loop, while the garbage collector, which has to stop
	// the loop's goroutine too, still completes.
	ctx, cancel := context.WithCancel(context.Background())
	release := m.InterruptOn(ctx)
	go func() {
		time.Sleep(20 * time.Millisecond)
		start := time.Now()
		runtime.GC()
		if took := time.Since(start); took > time.Second {
			fmt.Println("gc took", took)
		}
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	r = stopped(func() { m.Spin() })
	release()
	if err, ok := r.(error); ok && errors.Is(err, pkg.ErrInterrupted) {
		fmt.Println("interrupt ok")
	} else {
		fmt.Println("interrupt:", r)
	}
	// The interrupt was for that run only.
	if m.Count(10) == 10 {
		fmt.Println("after interrupt ok")
	}
	// So is one that comes after the run.
	ctx, cancel = context.WithCancel(context.Background())
	release = m.InterruptOn(ctx)
	m.Count(10)
	cancel()
	release()
	release()
	fmt.Println("after late interrupt:", stopped(func() { m.Count(200000) }))
	// Until it is released, every call stops. Others stay, and an Interrupt.
	outer := m.InterruptOn(ctx)
	inner := m.InterruptOn(ctx)
	fmt.Println("calls:", stopped(func() { m.Spin() }), stopped(func() { m.Spin() }))
	inner()
	fmt.Println("outer:", stopped(func() { m.Spin() }))
	m.Interrupt()
	outer()
	fmt.Println("Interrupt:", stopped(func() { m.Spin() }), stopped(func() { m.Count(200000) }))

	// A host function reads the steps the code has taken so far, and
	// can set a limit from inside.
	h.seen = nil
	m.Ticks(5)
	rising := len(h.seen) == 5
	for i := 1; i < len(h.seen); i++ {
		rising = rising && h.seen[i] > h.seen[i-1]
	}
	if rising {
		fmt.Println("host reads ok")
	} else {
		fmt.Println("host reads:", h.seen)
	}
	h.limitAt = 3
	h.seen = nil
	r = stopped(func() { m.Ticks(1000) })
	if err, ok := r.(error); ok && errors.Is(err, pkg.ErrStepLimit) && len(h.seen) < 20 {
		fmt.Println("limit from host ok")
	} else {
		fmt.Println("limit from host:", r, len(h.seen))
	}
}
`

const stepBudgetWant = `loop ok
nested ok
limit ok
long limit ok
within ok
largest limit: <nil>
recursion ok
recursion within ok
interrupt ok
after interrupt ok
after late interrupt: <nil>
calls: wasm: interrupted wasm: interrupted
outer: wasm: interrupted
Interrupt: wasm: interrupted <nil>
host reads ok
limit from host ok`

func TestStepBudget(t *testing.T) {
	t.Parallel()
	entry := []string{"count", "spin", "down", "ticks", "nested"}
	for _, c := range []struct {
		name string
		opts transpile.Options
	}{
		{name: "pure", opts: transpile.Options{PureOnly: true, EntryExports: entry, StepBudget: true}},
		{name: "asm", opts: transpile.Options{EntryExports: entry, StepBudget: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := buildMem64Main(t, "cg_step_budget.wasm", stepBudgetMain, c.opts)
			if got := runMem64(t, dir); got != stepBudgetWant {
				t.Fatalf("results =\n%s\nwant\n%s", got, stepBudgetWant)
			}
		})
	}
}

// Without the option, nothing of the step budget is emitted.
func TestStepBudgetOffEmitsNothing(t *testing.T) {
	bin := testfixture.Wasm(t, "cg_step_budget.wasm")
	m, err := transpile.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	res, err := transpile.Translate(&buf, m, transpile.Options{Package: "pkg", OutputImportPath: "m64test/pkg", PureOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	all := buf.String()
	for name, data := range res.AuxFiles {
		all += name + string(data)
	}
	// The functions keep their count in a local the emitter names; the
	// count lives in the instance's stepsLeft field.
	for _, word := range []string{"stepsLeft", "stepsOut", "steps.go", "stepBudget"} {
		if strings.Contains(all, word) {
			t.Errorf("the output without the option has %q", word)
		}
	}
}

// Threads count their own steps and share the instance's budget: a
// mutex handed between agents 100000 times gives the same result with
// the budget, and the steps of every agent are counted.
func TestStepBudgetWithThreads(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		opts transpile.Options
	}{
		{name: "pure", opts: transpile.Options{PureOnly: true, StepBudget: true}},
		{name: "asm", opts: transpile.Options{StepBudget: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := buildMem64Main(t, "cg_threads_mutex.wasm", `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
	fmt.Println(m.Run(), m.Steps() > 100000)
}
`, c.opts)
			if got := runMem64(t, dir); got != "100000 true" {
				t.Fatalf("got %q, want \"100000 true\"", got)
			}
		})
	}
}

// stopThreadsMain stops cg_step_budget_threads while two of its threads run,
// one in a loop and one in a wait. The program ends once they have ended.
const stopThreadsMain = `package main

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"time"

	"m64test/pkg"
	"m64test/pkg/base"
)

type host struct{ running chan bool }

func (h host) Running(*base.Module) { h.running <- true }

// end runs f and returns the error of the package it panics with.
func end(f func()) (end string) {
	defer func() {
		err, _ := recover().(error)
		end = fmt.Sprint(errors.Is(err, base.ErrInterrupted), errors.Is(err, base.ErrStepLimit))
	}()
	f()
	return ""
}

func waitForThreads() {
	for runtime.NumGoroutine() > 1 {
		runtime.Gosched()
	}
}

func main() {
	time.AfterFunc(time.Minute, func() { panic("a thread that should have ended runs") })
	interrupt := (*base.Module).Interrupt
	contextDone := func(m *base.Module) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		m.InterruptOn(ctx)
	}
	for _, c := range []struct {
		name          string
		before        func(m *base.Module)
		call          func(m *base.Module)
		threads       int
		whileTheseRun func(m *base.Module)
	}{
		{"loop, interrupted:", nil, func(m *base.Module) { pkg.Spin(m) }, 2, interrupt},
		{"loop, interrupted after the end of the waits:", nil, func(m *base.Module) { pkg.Spin(m) }, 2, func(m *base.Module) {
			base.EndAgents(m, base.ErrStepLimit)
			m.Interrupt()
		}},
		{"wait, interrupted:", nil, func(m *base.Module) { pkg.Join(m) }, 2, interrupt},
		{"wait, interrupted before the first thread:", interrupt, func(m *base.Module) { pkg.Early(m) }, 1, nil},
		{"wait, context done:", nil, func(m *base.Module) { pkg.Join(m) }, 2, contextDone},
		{"wait, context done before the first thread:", contextDone, func(m *base.Module) { pkg.Early(m) }, 1, nil},
		{"wait, limited:", func(m *base.Module) { m.SetStepLimit(1 << 20) }, func(m *base.Module) { pkg.Join(m) }, 2, nil},
	} {
		h := host{make(chan bool)}
		m := pkg.New(h)
		if c.before != nil {
			c.before(m)
		}
		ended := make(chan string)
		go func() { ended <- end(func() { c.call(m) }) }()
		for range c.threads {
			<-h.running
		}
		if c.whileTheseRun != nil {
			c.whileTheseRun(m)
		}
		fmt.Println(c.name, <-ended)
		waitForThreads()
		m.SetStepLimit(0)
		fmt.Println("later calls:", end(func() { pkg.Pause(m) }), end(func() { pkg.Count(m, 1<<20) }))
	}

	// Nothing is over for an instance without a thread, also if it had some.
	for threads := range 2 {
		h := host{make(chan bool)}
		m := pkg.New(h)
		for range threads {
			pkg.Short(m)
			<-h.running
		}
		waitForThreads()
		m.Interrupt()
		fmt.Println("alone:", end(func() { pkg.Alone(m) }))
		pkg.Pause(m)
		fmt.Println(pkg.Count(m, 1<<20))
	}
}
`

const stopThreadsWant = `loop, interrupted: true false
later calls: true false true false
loop, interrupted after the end of the waits: true false
later calls: false true true false
wait, interrupted: true false
later calls: true false true false
wait, interrupted before the first thread: true false
later calls: true false true false
wait, context done: true false
later calls: true false true false
wait, context done before the first thread: true false
later calls: true false true false
wait, limited: false true
later calls: false true false true
alone: true false
1048576
alone: true false
1048576`

// An Interrupt and the step limit end an instance that has threads with all of
// them, also those that wait, and not the process.
func TestStepBudgetStopsEveryThread(t *testing.T) {
	requireWithStepBudget(t, testfixture.Wasm(t, "cg_step_budget_threads.wasm"), stopThreadsMain, stopThreadsWant)
}

// requireWithStepBudget requires the output want of the program src with the
// module bin and its step budget, translated to Go and to assembly, into one
// package and into several. src calls the functions of the module as those of
// several packages.
func requireWithStepBudget(t *testing.T, bin []byte, src, want string) {
	t.Helper()
	for _, pure := range []bool{true, false} {
		for _, l := range layouts {
			t.Run(fmt.Sprintf("%s, pure %v", l.name, pure), func(t *testing.T) {
				src := src
				if l.module == "pkg" { // the exports are methods
					src = strings.NewReplacer("\t\"m64test/pkg/base\"\n", "", "base.", "pkg.", "pkg.New", "pkg.New", "pkg.", "(*pkg.Module).").Replace(src)
				}
				t.Parallel()
				dir := buildMem64Bin(t, bin, src, codegen.WithMultiPackageThreshold(transpile.Options{PureOnly: pure, StepBudget: true}, l.packageBytes))
				if got := runMem64(t, dir); got != want {
					t.Errorf("got:\n%s\nwant:\n%s", got, want)
				}
			})
		}
	}
}

// The start function, which the constructor calls, can have a limit. The steps
// that it leaves are the limit of the calls after it.
func TestStepBudgetOfTheStartFunction(t *testing.T) {
	const wat = `(module %s
		(import "env" "passes" (global $passes i32))
		%s
		(func $count (export "count") (param i32) (local i32)
			(loop $l
				(local.set 1 (i32.add (local.get 1) (i32.const 1)))
				(br_if $l (i32.ne (local.get 1) (local.get 0)))))
		(func $start (call $count (global.get $passes)))
		(start $start))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

type env int32

func (passes env) Passes(*base.Module) int32 { return int32(passes) }

func try(f func()) {
	defer func() { fmt.Println(recover()) }()
	f()
}

func main() {
	pkg.New(env(1000))
	try(func() { pkg.NewWithStepLimit(WASI, env(0), 10000) })
	m := pkg.NewWithStepLimit(WASI, env(1000), 10000)
	try(func() { pkg.Count(m, 1000) })
	try(func() { pkg.Count(m, 10000) })
	fmt.Println(m.Steps())
}
`
	const want = "wasm: step limit reached\n<nil>\nwasm: step limit reached\n10000"
	const wasi = `(import "wasi_snapshot_preview1" "sched_yield" (func (result i32)))`
	for name, c := range map[string]struct{ wasi, memory, arg string }{
		"memory":          {"", "(memory 1)", ""},
		"WASI":            {wasi, "", "base.NewWASI(base.WASIConfig{}), "},
		"WASI and memory": {wasi, "(memory 1)", "base.NewWASI(base.WASIConfig{}), "},
	} {
		t.Run(name, func(t *testing.T) {
			requireWithStepBudget(t, testfixture.WasmOf(t, fmt.Sprintf(wat, c.wasi, c.memory)), strings.ReplaceAll(src, "WASI, ", c.arg), want)
		})
	}
}

// An instance of a module that cannot start the threads it asks for, or never
// does, takes calls again after an Interrupt.
func TestStepBudgetWithoutThreadStart(t *testing.T) {
	const count = `(func (export "count") (param i32) (result i32) (local i32)
		(loop $l
		  (local.set 1 (i32.add (local.get 1) (i32.const 1)))
		  (br_if $l (i32.lt_u (local.get 1) (local.get 0))))
		(local.get 1))`
	for name, wat := range map[string]string{
		"without a memory": `(module (import "wasi" "thread-spawn" (func (param i32) (result i32)))
			(func (export "start") (result i32) (i32.const -1))` + count + `)`,
		"without wasi_thread_start": `(module (import "wasi" "thread-spawn" (func $spawn (param i32) (result i32)))
			(memory 1 1 shared) (func (export "start") (result i32) (call $spawn (i32.const 0)))` + count + `)`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := buildMem64Bin(t, testfixture.WasmOf(t, wat), `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
	fmt.Println(m.Start())
	m.Interrupt()
	func() {
		defer func() { fmt.Println(recover()) }()
		m.Count(1)
	}()
	fmt.Println(m.Count(1 << 20))
}
`, transpile.Options{PureOnly: true, StepBudget: true})
			if got, want := runMem64(t, dir), "-1\nwasm: interrupted\n1048576"; got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// The steps of threads that end within their first slice count: otherwise code
// that starts a thread for each part of its work would run past any limit.
func TestStepBudgetCountsShortThreads(t *testing.T) {
	bin := testfixture.WasmOf(t, `(module
		(import "env" "running" (func $running))
		(import "wasi" "thread-spawn" (func $spawn (param i32) (result i32)))
		(memory 1 1 shared)
		(func $count (export "count") (param $n i32)
		  (loop $l (br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1))))))
		(func (export "wasi_thread_start") (param i32 i32) (call $running) (call $count (local.get 1)))
		(func (export "start") (param i32) (drop (call $spawn (local.get 0)))))`)
	requireWithStepBudget(t, bin, `package main

import (
	"fmt"
	"runtime"

	"m64test/pkg"
	"m64test/pkg/base"
)

// host gets the module that each thread runs with.
type host struct{ thread chan *base.Module }

func (h host) Running(m *base.Module) { h.thread <- m }

func main() {
	h := host{make(chan *base.Module, 1)}
	m := pkg.New(h)
	thread := func(passes int32) uint64 {
		before := m.Steps()
		pkg.Start(m, passes)
		ofThread := <-h.thread
		for runtime.NumGoroutine() > 1 {
			runtime.Gosched()
		}
		// Apart from a few of the host's own calls, whose slice m has, they
		// count the same steps.
		if of, all := ofThread.Steps(), m.Steps(); of > all || all-of > 1000 {
			fmt.Println("steps of the thread's module:", of, "and of the instance's:", all)
		}
		return m.Steps() - before
	}
	fmt.Println(thread(60000) - thread(50000))
	const limit = 1 << 20
	m.SetStepLimit(limit)
	before := m.Steps()
	for range 100 {
		thread(60000)
	}
	// The steps of the host's own calls are in a slice that is not spent.
	took := m.Steps() - before
	fmt.Println(limit <= took && took < limit+1000)
	defer func() { fmt.Println(recover()) }()
	pkg.Count(m, 1<<20)
}
`, "10000\ntrue\nwasm: step limit reached")
}

// A bulk instruction takes a step for every 64 bytes or entries that it writes,
// also in a function that takes no other step, and a limit stops a loop of them,
// whether it is one of the code or of the host.
func TestStepBudgetCountsBulkInstructions(t *testing.T) {
	memory := func(addr string) string {
		return strings.ReplaceAll(`(func (export "fill") (param $n ADDR) (memory.fill (ADDR.const 0) (i32.const 1) (local.get $n)))
		(func (export "copy") (param $n ADDR) (memory.copy (ADDR.const 0) (ADDR.const 8) (local.get $n)))
		(func (export "init") (param $n i32) (memory.init $data (ADDR.const 0) (i32.const 0) (local.get $n)))
		(func (export "constant") (memory.fill (ADDR.const 0) (i32.const 1) (ADDR.const 640)))
		(func (export "short") (memory.fill (ADDR.const 0) (i32.const 1) (ADDR.const 63)))
		(func (export "loop") (param $passes i32)
		  (loop $l
		    (memory.fill (ADDR.const 0) (i32.const 1) (ADDR.const 1048576))
		    (br_if $l (local.tee $passes (i32.sub (local.get $passes) (i32.const 1))))))
		(data $data "`+strings.Repeat("0123456789abcdef", 40)+`")`, "ADDR", addr)
	}
	for _, m := range []struct{ name, wat, functions string }{
		{"32-bit memory", `(module (memory 16) (table $t 640 funcref) ` + memory("i32") + `
		(func (export "tableFill") (param $n i32) (table.fill $t (i32.const 0) (ref.null func) (local.get $n)))
		(func (export "tableCopy") (param $n i32) (table.copy $t $t (i32.const 0) (i32.const 0) (local.get $n)))
		(func $f (export "tableInit") (param $n i32) (table.init $t $elems (i32.const 0) (i32.const 0) (local.get $n)))
		(elem $elems func` + strings.Repeat(" $f", 640) + `)
		(func (export "vector") (param $n i32)
		  (memory.fill (i32.const 0) (i32.const 1) (i32x4.extract_lane 0 (i32x4.splat (local.get $n))))))`,
			"pkg.Fill, pkg.Copy, pkg.Init, pkg.TableFill, pkg.TableCopy, pkg.TableInit, pkg.Vector"},
		{"64-bit memory", `(module (memory i64 16) ` + memory("i64") + `)`,
			"func(m *base.Module, n int32) { pkg.Fill(m, int64(n)) }, func(m *base.Module, n int32) { pkg.Copy(m, int64(n)) }, pkg.Init"},
	} {
		t.Run(m.name, func(t *testing.T) {
			requireWithStepBudget(t, testfixture.WasmOf(t, m.wat), `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

func main() {
	m := pkg.New()
	steps := func(f func()) uint64 {
		before := m.Steps()
		f()
		return m.Steps() - before
	}
	for _, f := range []func(*base.Module, int32){`+m.functions+`} {
		if none, some := steps(func() { f(m, 63) }), steps(func() { f(m, 640) }); some-none != 10 {
			fmt.Println("steps of 63 and 640:", none, some)
		}
	}
	fmt.Println(steps(func() { pkg.Constant(m) }) - steps(func() { pkg.Short(m) }))

	// 10 calls take all steps, and the next one starts with none too many.
	// Those after it stop, all of them, until there is another limit. (The
	// first one stops at the last step of the one before, see Steps.)
	for range 2 {
		m.SetStepLimit(100)
		ran, stopped := 0, 0
		took := steps(func() {
			for range 20 {
				func() {
					defer func() {
						if recover() != nil {
							stopped++
						}
					}()
					pkg.Constant(m)
					ran++
				}()
			}
		})
		fmt.Println(ran, stopped, took)
	}

	m.SetStepLimit(1 << 20)
	defer func() { fmt.Println(recover()) }()
	pkg.Loop(m, 1000)
}
`, "10\n11 9 109\n11 9 109\nwasm: step limit reached")
		})
	}
}

// The steps of a callee that throws count, when its caller catches the
// exception: otherwise code that throws and catches in a loop would run
// past any limit.
func TestStepBudgetCountsCodeThatThrows(t *testing.T) {
	for _, c := range []struct {
		name string
		opts transpile.Options
	}{
		{name: "pure", opts: transpile.Options{PureOnly: true, StepBudget: true, EntryExports: []string{"caught", "caughtBreak"}}},
		{name: "asm", opts: transpile.Options{StepBudget: true, EntryExports: []string{"caught", "caughtBreak"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := buildMem64Main(t, "cg_step_budget_eh.wasm", `package main

import (
	"errors"
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
	before := m.Steps()
	sum := m.Caught(10, 0)
	short := m.Steps() - before
	before = m.Steps()
	m.Caught(10, 1000)
	long := m.Steps() - before
	fmt.Println(sum, long-short)
	before = m.Steps()
	m.CaughtBreak(10, 0)
	short = m.Steps() - before
	before = m.Steps()
	m.CaughtBreak(10, 1000)
	long = m.Steps() - before
	fmt.Println(long - short)
	for _, f := range []func(){func() { m.Caught(1000, 1000) }, func() { m.CaughtBreak(1000, 1000) }} {
		m.SetStepLimit(5000)
		func() {
			defer func() {
				r := recover()
				err, ok := r.(error)
				fmt.Println(ok && errors.Is(err, pkg.ErrStepLimit))
			}()
			f()
		}()
	}
}
`, c.opts)
			if want := "0 10000\n10000\ntrue\ntrue"; runMem64(t, dir) != want {
				t.Fatalf("got %q, want %q", runMem64(t, dir), want)
			}
		})
	}
}
