package lower

import "github.com/goccy/wasm2go/internal/wasm"

// UsedImports returns the imported globals and tables, by their indexes, that
// the live functions of mod use, that the initial values of its own globals
// depend on, or that its segments have to do with.
func UsedImports(mod *wasm.Module, live func(funcIdx uint32) bool) (globals map[uint32]wasm.Import, tables map[uint32]bool, err error) {
	globals, tables = map[uint32]wasm.Import{}, map[uint32]bool{}
	if mod.NumImportedGlobals == 0 && mod.NumImportedTables == 0 {
		return globals, tables, nil
	}
	useGlobal := func(idx uint32) {
		if imp, ok := mod.GlobalImport(idx); ok {
			globals[idx] = imp
		}
	}
	useTable := func(idx uint32) {
		if idx < mod.NumImportedTables {
			tables[idx] = true
		}
	}
	var code []*wasm.InstrReader
	for _, g := range mod.Globals {
		code = append(code, wasm.NewInstrReader(g.Init))
	}
	for _, seg := range mod.Elements {
		code = append(code, wasm.NewInstrReader(seg.Offset))
		if seg.Late() { // else it is in a table of the module, or empty
			useTable(seg.TableIdx)
		}
		for _, elem := range seg.FuncIdxs {
			if idx, ok := wasm.ElemGlobal(elem); ok {
				useGlobal(idx)
			}
		}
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
			return nil, nil, err
		}
		code = append(code, r)
	}
	for _, r := range code {
		for !r.EOF() {
			op, err := r.ReadByte()
			if err != nil {
				return nil, nil, err
			}
			at := r.Pos()
			if err := r.SkipImmediates(op); err != nil {
				return nil, nil, err
			}
			indexes, err := immediateIndexes(op, r.Src()[at:r.Pos()])
			if err != nil {
				return nil, nil, err
			}
			switch op {
			case wasm.OpGlobalGet, wasm.OpGlobalSet:
				useGlobal(indexes[0])
			case wasm.OpTableGet, wasm.OpTableSet:
				useTable(indexes[0])
			case wasm.OpCallIndirect, wasm.OpReturnCallIndirect:
				useTable(indexes[1])
			case wasm.OpPrefixFC:
				switch indexes[0] {
				case 12: // table.init
					useTable(indexes[2])
				case 14: // table.copy
					useTable(indexes[1])
					useTable(indexes[2])
				case 15, 16, 17: // table.grow, table.size, table.fill
					useTable(indexes[1])
				}
			}
		}
	}
	return globals, tables, nil
}

// immediateIndexes returns the immediates imm of an instruction that names
// globals or tables, all of them numbers, those of the prefix 0xfc after the
// number of the instruction; nil for other instructions.
func immediateIndexes(op byte, imm []byte) ([]uint32, error) {
	switch op {
	case wasm.OpGlobalGet, wasm.OpGlobalSet, wasm.OpTableGet, wasm.OpTableSet,
		wasm.OpCallIndirect, wasm.OpReturnCallIndirect, wasm.OpPrefixFC:
	default:
		return nil, nil
	}
	var out []uint32
	for r := wasm.NewInstrReader(imm); !r.EOF(); {
		idx, err := r.ReadU32()
		if err != nil {
			return nil, err
		}
		out = append(out, idx)
	}
	return out, nil
}
