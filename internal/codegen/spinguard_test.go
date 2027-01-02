package codegen_test

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// translateSpinguard translates the spinguard fixture and returns the
// primary source, the concatenation of every emitted file (function
// bodies land in sidecar files), and the Translate result.
func translateSpinguard(t *testing.T, opts codegen.Options) (string, string, codegen.Result) {
	t.Helper()
	opts.Package, opts.OutputImportPath = "pkg", "gentest/pkg"
	bin := testfixture.Wasm(t, "spinguard.wasm")
	mod, err := wasm.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	res, err := codegen.Translate(&buf, mod, opts)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	all := buf.String()
	for _, data := range res.Files {
		all += "\n" + string(data)
	}
	return buf.String(), all, res
}

// TestSpinGuardInjection pins where the bare-atomic-spin preemption
// guard lands: exactly the bare spin loops (i32 and i64 waits with no
// call in the body, a big-bodied one, and a compare-exchange retried with
// no call) get a spinRelax call and the counter local; the
// same wait with a direct call in the body, and a loop spinning on a
// plain (non-atomic) load, must stay untouched.
func TestSpinGuardInjection(t *testing.T) {
	_, all, _ := translateSpinguard(t, codegen.Options{})
	// The guard: the counter steps, and once in an interval (a mask of
	// the counter) the loop calls spinRelax. The counter is a local whose
	// name the emitter picks.
	guards := regexp.MustCompile(`(\w+)\+\+\n\s*if (\w+)&(\d+) == 0 \{\n\s*spinRelax\(\)`).FindAllStringSubmatch(all, -1)
	if len(guards) != 4 {
		t.Errorf("spin guard sites = %d, want 4 (bare_spin, bare_spin64, big_spin, rmw_spin)", len(guards))
	}
	masks := map[string]int{}
	for _, g := range guards {
		if g[1] != g[2] {
			t.Errorf("spin guard steps %s but tests %s", g[1], g[2])
		}
		masks[g[3]]++
		// The counter is a uint32 local.
		decl := regexp.MustCompile(`\bvar (\w+, )*` + regexp.QuoteMeta(g[1]) + `(, \w+)* uint32\n`)
		if !decl.MatchString(all) {
			t.Errorf("spin guard counter %s has no uint32 declaration", g[1])
		}
	}
	// The minimal spins get the widest interval; big_spin's body carries
	// dozens of values, so its derived interval is proportionally
	// shorter — the guard budget is time, not iterations.
	if masks["16383"] != 3 {
		t.Errorf("spin guard cold branches at max interval = %d, want 3", masks["16383"])
	}
	if masks["2047"] != 1 {
		t.Errorf("spin guard cold branches at derived big-body interval = %d, want 1", masks["2047"])
	}
	// The loop that nothing leaves calls it each time, unless it counts its steps:
	// it has a call for them.
	eachTime := regexp.MustCompile(`\n\s*spinRelax\(\)`)
	_, counted, _ := translateSpinguard(t, codegen.Options{StepBudget: true})
	if got, steps := len(eachTime.FindAllString(all, -1))-len(guards), len(eachTime.FindAllString(counted, -1))-len(guards); got != 1 || steps != 0 {
		t.Errorf("calls of spinRelax beside the guards = %d, and %d with a step budget, want 1 (endless) and 0", got, steps)
	}
	if !strings.Contains(all, "func spinRelax(") {
		t.Error("spinRelax helper source not included")
	}
	// The guard's oversubscription gauge is package state the helper
	// extraction cannot carry: the runtime template must declare it.
	if !strings.Contains(all, "var spinAgents int32") || !strings.Contains(all, "var spinOversubscribed uint32") {
		t.Error("spinAgents gauge / spinOversubscribed flag not declared alongside spinRelax")
	}
}

// TestSpinGuardRuns compiles and runs the guarded output: the wait
// condition fails on the first check (memory is zeroed, the argument is
// nonzero), so each spin executes its guard once and returns. This is
// the compile-level assertion that the injected statements are legal Go
// in both loop shapes.
func TestSpinGuardRuns(t *testing.T) {
	src, _, res := translateSpinguard(t, codegen.Options{})
	main := `package main

import (
	"fmt"
	"gentest/pkg"
)

func main() {
	m := pkg.New()
	m.BigSpin(1) // exits on the first check; pins that the guarded big-body loop runs
	fmt.Println(m.BareSpin(1), m.BareSpin64(1), m.SpinWithCall(1), m.PlainLoop(1), m.RmwSpin(7))
}
`
	got := runGoSnippetNoRace(t, src, main, res.Sidecars, filesWithAux(res))
	if strings.TrimSpace(got) != "0 0 0 0 7" {
		t.Errorf("guarded spins: got %q, want \"0 0 0 0 7\"", got)
	}
}
