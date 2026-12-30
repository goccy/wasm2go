package transpile_test

import (
	"bytes"
	"io"
	"sync"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// TestConcurrentTranslations: a program can translate several modules at the
// same time. `make test-race` runs this test, by its name, with the race
// detector, which can report a variable that two of the translations use
// without a lock, but does not in every run. All translations start together,
// and each module is translated twice, so that code that only one module
// reaches runs in two goroutines too. Some modules become one package and some
// several.
func TestConcurrentTranslations(t *testing.T) {
	defer transpile.SetMultiPackageThreshold(256)()
	var wg sync.WaitGroup
	start := make(chan struct{})
	for fixture, opts := range map[string]transpile.Options{
		"arith":               {DirectAsmFuncs: []string{"fn0", "fn1", "fn2"}},
		"cg_atomics_rmw":      {},
		"cg_bulkmem":          {},
		"cg_func_import_refs": {},
		"cg_globals":          {},
		"cg_indirect":         {},
		"cg_mem64":            {Memory64InstanceLimit: true},
		"cg_memops":           {},
		"cg_simd_loop":        {SIMDUnroll: 4, FuseLoops: true},
		"cg_step_budget_eh":   {StepBudget: true},
		"cg_wasi_proc_fork":   {PureOnly: true},
	} {
		bin := testfixture.Wasm(t, fixture)
		opts.Package, opts.OutputImportPath = "pkg", "example.com/pkg"
		for range 2 {
			wg.Go(func() {
				<-start
				if _, err := transpile.Transpile(bytes.NewReader(bin), io.Discard, opts); err != nil {
					t.Errorf("%s: %v", fixture, err)
				}
			})
		}
	}
	close(start)
	wg.Wait()
}
