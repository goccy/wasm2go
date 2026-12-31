package lower

import "github.com/goccy/wasm2go/internal/wasm"

// UsedImportedGlobals returns the imported globals, by their indexes, that
// the live functions of mod read or write, or that the initial values of its own
// globals or the places of its segments depend on.
func UsedImportedGlobals(mod *wasm.Module, live func(funcIdx uint32) bool) (map[uint32]wasm.Import, error) {
	used := map[uint32]wasm.Import{}
	if mod.NumImportedGlobals == 0 {
		return used, nil
	}
	var code []*wasm.InstrReader
	for _, g := range mod.Globals {
		code = append(code, wasm.NewInstrReader(g.Init))
	}
	for _, seg := range mod.Elements {
		code = append(code, wasm.NewInstrReader(seg.Offset))
	}
	for _, seg := range mod.Datas {
		code = append(code, wasm.NewInstrReader(seg.Offset))
	}
	for i := range mod.Functions {
		if !live(mod.NumImportedFuncs + uint32(i)) {
			continue
		}
		r := wasm.NewInstrReader(mod.Functions[i].Body)
		if err := skipLocalDecls(r); err != nil {
			return nil, err
		}
		code = append(code, r)
	}
	for _, r := range code {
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
				if imp, ok := mod.GlobalImport(idx); ok {
					used[idx] = imp
				}
				continue
			}
			if err := r.SkipImmediates(op); err != nil {
				return nil, err
			}
		}
	}
	return used, nil
}
