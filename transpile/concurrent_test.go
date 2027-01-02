package transpile_test

import (
	"bytes"
	"io"
	"reflect"
	"runtime"
	"sync"
	"testing"
	"weak"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// TestConcurrentTranslations: a program can translate several modules at the
// same time. `make test-race` runs this test, by its name, with the race
// detector, which can report a variable that two of the translations use
// without a lock, but does not in every run. All translations start together,
// and each module is parsed by two goroutines, which then translate one and the
// same Module, so that code that only one module reaches runs in two goroutines
// too. Some modules become one package and some several.
func TestConcurrentTranslations(t *testing.T) {
	defer transpile.SetMultiPackageThreshold(256)()
	var wg sync.WaitGroup
	start := make(chan struct{})
	for fixture, opts := range map[string]transpile.Options{
		"arith":               {},
		"cg_atomics_rmw":      {},
		"cg_bulkmem":          {},
		"cg_func_import_refs": {},
		"cg_globals":          {},
		"cg_indirect":         {},
		"cg_mem64":            {Memory64InstanceLimit: true},
		"cg_memops":           {},
		"cg_simd_loop":        {},
		"cg_step_budget_eh":   {StepBudget: true},
		"cg_wasi_proc_fork":   {PureOnly: true},
	} {
		bin := testfixture.Wasm(t, fixture)
		m, err := transpile.Parse(bytes.NewReader(bin))
		if err != nil {
			t.Fatal(err)
		}
		opts.Package, opts.OutputImportPath = "pkg", "example.com/pkg"
		for range 2 {
			wg.Go(func() {
				<-start
				if _, err := transpile.Parse(bytes.NewReader(bin)); err != nil {
					t.Errorf("%s: %v", fixture, err)
				}
				if _, err := transpile.Translate(io.Discard, m, opts); err != nil {
					t.Errorf("%s: %v", fixture, err)
				}
			})
		}
	}
	close(start)
	wg.Wait()
}

// Translate neither changes the module, whose tables and tags it shares with
// others here, nor keeps anything of it.
func TestTranslateLeavesTheModule(t *testing.T) {
	bin := testfixture.WasmOf(t, `(module
	  (import "env" "table" (table $imported 1 funcref))
	  (import "env" "tag" (tag))
	  (table (export "table") 1 funcref)
	  (tag (export "tag"))
	  (func (export "f") (result i32) (table.size $imported)))`)
	parse := func() *transpile.Module {
		m, err := transpile.Parse(bytes.NewReader(bin))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := parse()
	opts := transpile.Options{Package: "pkg", PureOnly: true, EntryExports: []string{"table", "tag", "f"}}
	if _, err := transpile.Translate(io.Discard, m, opts); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m, parse()) {
		t.Error("the translation changes the module")
	}
	functions := weak.Make(&m.Functions[0])
	runtime.GC()
	if functions.Value() != nil {
		t.Error("something keeps the functions of a translated module")
	}
}
