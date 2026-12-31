package lower

import "github.com/goccy/wasm2go/internal/wasm"

// UsedImportedGlobals returns the imported globals, by their indexes, that
// the live functions of mod read or write, that its own globals take their
// initial values from, or its segments their places.
func UsedImportedGlobals(mod *wasm.Module, live func(funcIdx uint32) bool) (map[uint32]wasm.Import, error) {
	used := map[uint32]wasm.Import{}
	if mod.NumImportedGlobals == 0 {
		return used, nil
	}
	use := func(idx uint32) {
		if imp, ok := mod.GlobalImport(idx); ok {
			used[idx] = imp
		}
	}
	useConst := func(expr []byte) {
		if idx, ok := wasm.ConstGlobal(expr); ok {
			use(idx)
		}
	}
	for _, g := range mod.Globals {
		useConst(g.Init)
	}
	for _, seg := range mod.Elements {
		useConst(seg.Offset)
	}
	for _, seg := range mod.Datas {
		useConst(seg.Offset)
	}
	for i := range mod.Functions {
		if !live(mod.NumImportedFuncs + uint32(i)) {
			continue
		}
		r := wasm.NewInstrReader(mod.Functions[i].Body)
		if err := skipLocalDecls(r); err != nil {
			return nil, err
		}
		for !r.EOF() {
			op, err := r.ReadByte()
			if err != nil {
				return nil, err
			}
			if op == wasm.OpGlobalGet || op == wasm.OpGlobalSet {
				idx, err := r.ReadU32()
				if err != nil {
					return nil, err
				}
				use(idx)
				continue
			}
			if err := r.SkipImmediates(op); err != nil {
				return nil, err
			}
		}
	}
	return used, nil
}
