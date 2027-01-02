// Package benchmark compares the speed of a translated module with that of two
// engines which compile it to machine code in the running program. "make
// benchmark" translates testdata/kernels.wasm to the package kernels and runs
// it.
package benchmark

import (
	"context"
	_ "embed"
	"testing"

	"github.com/bytecodealliance/wasmtime-go/v45"
	"github.com/tetratelabs/wazero"

	"github.com/goccy/wasm2go/benchmark/kernels"
)

//go:embed testdata/kernels.wasm
var module []byte

var names = []string{
	// With vectors, of kernels.c.
	"scale_rows", "scale_columns", "colors", "transform", "quantize", "search", "hadamard", "predict", "blend",
	// Without vectors, of scalar.c.
	"calls", "sha256", "nbody", "matmul", "sieve", "sort", "hashtable", "interpreter", "strings", "mix64",
}

// rounds is how often a kernel repeats its work in a call. Some do not do the
// same each time, so the test has the rounds of the benchmark.
const rounds = 5

// instance is the module in an engine, after its function setup.
type instance struct {
	kernels map[string]func(rounds int32)
	sum     func() int32 // of what the kernels wrote
}

var engines = []struct {
	name string
	load func(testing.TB) instance
}{
	{"wazero", viaWazero}, {"wasmtime", viaWasmtime}, {"wasm2go", translated},
}

func viaWazero(tb testing.TB) instance {
	ctx := tb.Context()
	r := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigCompiler())
	tb.Cleanup(func() {
		if err := r.Close(context.Background()); err != nil {
			tb.Error(err)
		}
	})
	m, err := r.Instantiate(ctx, module)
	if err != nil {
		tb.Fatal(err)
	}
	function := func(name string) func(stack ...uint64) uint64 {
		f := m.ExportedFunction(name)
		return func(stack ...uint64) uint64 {
			if err := f.CallWithStack(ctx, stack); err != nil {
				tb.Fatal(err)
			}
			return stack[0]
		}
	}
	function("setup")(0)
	sum := function("sum")
	in := instance{map[string]func(int32){}, func() int32 { return int32(sum(0)) }}
	for _, name := range names {
		f := function(name)
		in.kernels[name] = func(rounds int32) { f(uint64(rounds)) }
	}
	return in
}

func viaWasmtime(tb testing.TB) instance {
	engine := wasmtime.NewEngine()
	store := wasmtime.NewStore(engine)
	m, err := wasmtime.NewModule(engine, module)
	if err != nil {
		tb.Fatal(err)
	}
	wi, err := wasmtime.NewInstance(store, m, nil)
	if err != nil {
		tb.Fatal(err)
	}
	function := func(name string) func(args ...any) any {
		f := wi.GetFunc(store, name)
		return func(args ...any) any {
			result, err := f.Call(store, args...)
			if err != nil {
				tb.Fatal(err)
			}
			return result
		}
	}
	function("setup")()
	sum := function("sum")
	in := instance{map[string]func(int32){}, func() int32 { return sum().(int32) }}
	for _, name := range names {
		f := function(name)
		in.kernels[name] = func(rounds int32) { f(rounds) }
	}
	return in
}

func translated(testing.TB) instance {
	m := kernels.New()
	m.Setup()
	return instance{map[string]func(int32){
		"scale_rows": m.ScaleRows, "scale_columns": m.ScaleColumns, "colors": m.Colors,
		"transform": m.Transform, "quantize": m.Quantize, "search": m.Search,
		"hadamard": m.Hadamard, "predict": m.Predict, "blend": m.Blend,
		"calls": m.Calls, "sha256": m.Sha256, "nbody": m.Nbody, "matmul": m.Matmul, "sieve": m.Sieve,
		"sort": m.Sort, "hashtable": m.Hashtable, "interpreter": m.Interpreter, "strings": m.Strings, "mix64": m.Mix64,
	}, m.Sum}
}

// TestKernels compares the results: a fast wrong kernel is worth nothing.
func TestKernels(t *testing.T) {
	want := map[string]int32{}
	for _, engine := range engines {
		in := engine.load(t)
		for _, name := range names {
			before := in.sum()
			in.kernels[name](rounds)
			got := in.sum()
			if got == before {
				t.Errorf("%s of %s writes nothing", name, engine.name)
			}
			if first, ok := want[name]; !ok {
				want[name] = got
			} else if got != first {
				t.Errorf("the sum after %s of %s is %d, after that of %s %d", name, engine.name, got, engines[0].name, first)
			}
		}
	}
}

func BenchmarkKernels(b *testing.B) {
	for _, engine := range engines {
		b.Run("engine="+engine.name, func(b *testing.B) {
			in := engine.load(b)
			for _, name := range names {
				b.Run("kernel="+name, func(b *testing.B) {
					for b.Loop() {
						in.kernels[name](rounds)
					}
				})
			}
		})
	}
}
