package codegen

import (
	"reflect"

	"github.com/goccy/wasm2go/internal/wasm"
)

// wasiWideABI reports whether the imports of a memory64 module that the
// wasi runtime serves bind to the *64 methods of their names (the widened
// ABI, wasiABI64) rather than to the methods without the suffix (the
// wasm32 ABI, wasiABI32). A memory64 module normally declares the widened
// signatures. One may instead keep preview 1's wasm32 signatures and
// record layouts, with every address it passes below 4 GiB (a guest whose
// own code speaks the wasm32 ABI over a 64-bit memory); then all its
// imports bind to the wasm32 methods, so that the interface its host
// implements has the wasm32 names throughout. A module speaks one ABI,
// and its types say which: the wasm32 one when one of its imports keeps
// the wasm32 signature (wasiNarrowImport). An import whose two methods
// have the same signature (no argument is an address or a size) says
// nothing, and goes with the others.
func (t *translator) wasiWideABI() bool {
	for _, imp := range t.mod.Imports {
		if imp.Kind == wasm.ImportFunc && servedByWASI(imp.Module) && t.wasiNarrowImport(imp) {
			return false
		}
	}
	return true
}

// wasiNarrowImport reports whether imp, an import the wasi runtime
// serves, keeps the wasm32 ABI: its type is the signature of the method
// of its name without the *64 suffix, and not that of the *64 one.
func (t *translator) wasiNarrowImport(imp wasm.Import) bool {
	if int(imp.TypeIdx) >= len(t.mod.Types) {
		return false
	}
	ft := t.mod.Types[imp.TypeIdx]
	name := capitalize(MangleID(imp.Name))
	return wasiStubsMethodTakes(name, ft) && !wasiStubsMethodTakes(name+"64", ft)
}

var (
	wasiStubsType  = reflect.TypeFor[*WasiStubs]()
	wasiModuleType = reflect.TypeFor[*Module]()
)

// wasiStubsMethodTakes reports whether WasiStubs has a binding named name
// (a method that takes the Module first) whose parameters after the
// Module and whose results are those of ft. The bindings are in
// wasip1_native.go, which every platform builds, so the answer does not
// depend on the host that translates.
func wasiStubsMethodTakes(name string, ft wasm.FuncType) bool {
	m, ok := wasiStubsType.MethodByName(name)
	if !ok {
		return false
	}
	mt := m.Type // the receiver first
	if mt.NumIn() != 2+len(ft.Params) || mt.In(1) != wasiModuleType || mt.NumOut() != len(ft.Results) {
		return false
	}
	for i, p := range ft.Params {
		if !goTypeIsWasm(mt.In(2+i), p) {
			return false
		}
	}
	for i, r := range ft.Results {
		if !goTypeIsWasm(mt.Out(i), r) {
			return false
		}
	}
	return true
}

// goTypeIsWasm reports whether a binding's Go parameter or result type is
// the one a wasm value of type v has.
func goTypeIsWasm(t reflect.Type, v wasm.ValType) bool {
	switch v {
	case wasm.ValI32:
		return t.Kind() == reflect.Int32
	case wasm.ValI64:
		return t.Kind() == reflect.Int64
	case wasm.ValF32:
		return t.Kind() == reflect.Float32
	case wasm.ValF64:
		return t.Kind() == reflect.Float64
	}
	return false
}

// threadStartArg64 reports whether the start_arg of the module's
// wasi-threads is an i64: the parameter of its thread-spawn import, else
// the last parameter of its wasi_thread_start export, as the module
// declares them. A memory64 module passes a 64-bit pointer there, unless
// it keeps the wasm32 ABI (see wasiWideABI); a module with neither
// gets the width of its memory.
func (t *translator) threadStartArg64() bool {
	for _, imp := range t.mod.Imports {
		if imp.Kind == wasm.ImportFunc && importHandledInternally(imp) {
			return threadSpawnArg64(t.mod.Types[imp.TypeIdx])
		}
	}
	if start, ok := t.funcExport("wasi_thread_start"); ok {
		if ps := t.mod.FuncTypeOf(start).Params; len(ps) > 0 {
			return ps[len(ps)-1] == wasm.ValI64
		}
	}
	return t.mod.Memory64()
}

// threadSpawnArg64 reports whether a thread-spawn import of type ft takes
// its start_arg as an i64.
func threadSpawnArg64(ft wasm.FuncType) bool {
	return len(ft.Params) == 1 && ft.Params[0] == wasm.ValI64
}
