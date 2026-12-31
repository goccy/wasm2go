package transpile_test

import (
	"bytes"
	"strings"
	"testing"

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
	release := context.AfterFunc(ctx, m.Interrupt)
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
recursion ok
recursion within ok
interrupt ok
after interrupt ok
host reads ok
limit from host ok`

func TestStepBudget(t *testing.T) {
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

// Fused loops have no Go code to take steps: the option is refused with the
// budget.
func TestStepBudgetRefusesLoopsWithoutGoCode(t *testing.T) {
	m, err := transpile.Parse(bytes.NewReader(testfixture.Wasm(t, "cg_step_budget.wasm")))
	if err != nil {
		t.Fatal(err)
	}
	opts := transpile.Options{Package: "pkg", OutputImportPath: "m64test/pkg", StepBudget: true, FuseLoops: true}
	if _, err := transpile.Translate(&bytes.Buffer{}, m, opts); err == nil {
		t.Errorf("%+v: translated", opts)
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
