package wasm

import (
	"errors"
	"fmt"
	"math"
)

// validator validates a module. It has the types of what the module has of each
// kind by the index in the code: of the imported ones, and then of the defined
// ones.
type validator struct {
	*Module
	funcs   []uint32 // the indexes of the types
	tables  []TableType
	mems    []MemoryType
	globals []GlobalType
	tags    []Tag
}

// validate returns an error if the module breaks a rule of the specification.
// The declarations, which are all that the module has besides the bodies of its
// functions, come first: the validation of the bodies relies on them.
func (m *Module) validate() error {
	v := validator{Module: m}
	for _, imp := range m.Imports {
		switch imp.Kind {
		case ImportFunc:
			v.funcs = append(v.funcs, imp.TypeIdx)
		case ImportTable:
			v.tables = append(v.tables, imp.Table)
		case ImportMemory:
			v.mems = append(v.mems, imp.Memory)
		case ImportGlobal:
			v.globals = append(v.globals, imp.Global)
		case ImportTag:
			v.tags = append(v.tags, imp.Tag)
		}
	}
	for _, fn := range m.Functions {
		v.funcs = append(v.funcs, fn.TypeIdx)
	}
	v.tables = append(v.tables, m.Tables...)
	v.mems = append(v.mems, m.Memories...)
	for _, g := range m.Globals {
		v.globals = append(v.globals, g.Type)
	}
	v.tags = append(v.tags, m.Tags...)
	return v.validate()
}

func (v *validator) validate() error {
	for i, typ := range v.funcs {
		if err := has("type", typ, len(v.Types)); err != nil {
			return fmt.Errorf("function %d: %w", i, err)
		}
	}
	for i, fn := range v.Functions {
		if fn.Body == nil {
			return fmt.Errorf("function %d has no body", int(v.NumImportedFuncs)+i)
		}
	}
	for i, tab := range v.tables {
		if err := tab.validate(); err != nil {
			return fmt.Errorf("table %d: %w", i, err)
		}
	}
	for i, mem := range v.mems {
		if err := mem.validate(); err != nil {
			return fmt.Errorf("memory %d: %w", i, err)
		}
	}
	for i, tag := range v.tags {
		if err := has("type", tag.TypeIdx, len(v.Types)); err != nil {
			return fmt.Errorf("tag %d: %w", i, err)
		}
		if len(v.Types[tag.TypeIdx].Results) != 0 {
			return fmt.Errorf("tag %d: type %d has results", i, tag.TypeIdx)
		}
	}
	for i, g := range v.Globals {
		if err := v.validateConstExpr(g.Init, g.Type.Type, v.globals); err != nil {
			return fmt.Errorf("global %d: %w", int(v.NumImportedGlobals)+i, err)
		}
	}
	names := make(map[string]bool, len(v.Exports))
	for _, exp := range v.Exports {
		if names[exp.Name] {
			return fmt.Errorf("two exports have the name %.100q", exp.Name)
		}
		names[exp.Name] = true
		if err := v.validateExport(exp); err != nil {
			return fmt.Errorf("export %.100q: %w", exp.Name, err)
		}
	}
	if v.Start != nil {
		if err := has("function", *v.Start, len(v.funcs)); err != nil {
			return fmt.Errorf("start: %w", err)
		}
		if ft := v.Types[v.funcs[*v.Start]]; len(ft.Params)+len(ft.Results) != 0 {
			return fmt.Errorf("start: function %d has parameters or results", *v.Start)
		}
	}
	for i, seg := range v.Elements {
		if err := v.validateElements(seg); err != nil {
			return fmt.Errorf("element segment %d: %w", i, err)
		}
	}
	for i, seg := range v.Datas {
		if err := v.validateData(seg); err != nil {
			return fmt.Errorf("data segment %d: %w", i, err)
		}
	}
	return v.validateBodies()
}

// has returns an error if the module, which has n of the kind, has none with
// the index idx.
func has(kind string, idx uint32, n int) error {
	if uint64(idx) >= uint64(n) {
		return fmt.Errorf("the module has no %s %d", kind, idx)
	}
	return nil
}

func (v *validator) validateExport(exp Export) error {
	switch exp.Kind {
	case ExportFunc:
		return has("function", exp.Index, len(v.funcs))
	case ExportTable:
		return has("table", exp.Index, len(v.tables))
	case ExportMemory:
		return has("memory", exp.Index, len(v.mems))
	case ExportGlobal:
		return has("global", exp.Index, len(v.globals))
	case ExportTag:
		return has("tag", exp.Index, len(v.tags))
	}
	return fmt.Errorf("unknown kind 0x%02x", byte(exp.Kind))
}

func (v *validator) validateElements(seg ElementSegment) error {
	if seg.Passive {
		return nil
	}
	if err := has("table", seg.TableIdx, len(v.tables)); err != nil {
		return err
	}
	tab := v.tables[seg.TableIdx]
	if !seg.ElemType.isSubtypeOf(tab.ElemType) {
		return fmt.Errorf("elements of the type %v in a table of %v", seg.ElemType, tab.ElemType)
	}
	return v.validateConstExpr(seg.Offset, tab.Limits.addrType(), v.globals)
}

func (v *validator) validateData(seg DataSegment) error {
	if seg.Passive {
		return nil
	}
	if err := has("memory", seg.MemIdx, len(v.mems)); err != nil {
		return err
	}
	return v.validateConstExpr(seg.Offset, v.mems[seg.MemIdx].Limits.addrType(), v.globals)
}

// validateConstExpr returns an error if the constant expression expr, which
// readConstExpr returned, does not give a value of the type want. The types of
// the imported globals are the first ones of globals.
func (m *Module) validateConstExpr(expr []byte, want ValType, globals []GlobalType) error {
	r := NewInstrReader(expr)
	op, err := r.ReadByte()
	if err != nil {
		return err
	}
	var got ValType
	switch op {
	case OpI32Const:
		got = ValI32
	case OpI64Const:
		got = ValI64
	case OpF32Const:
		got = ValF32
	case OpF64Const:
		got = ValF64
	case OpPrefixFD:
		got = ValV128
	case OpRefNull:
		t, err := r.ReadByte()
		if err != nil {
			return err
		}
		got = ValType(t) // see readConstExpr
	case OpRefFunc:
		got = ValFuncref
		idx, err := r.ReadU32()
		if err != nil {
			return err
		}
		if err := has("function", idx, int(m.NumImportedFuncs)+len(m.Functions)); err != nil {
			return err
		}
	case OpGlobalGet: // of an imported global: readConstExpr replaces the others
		idx, err := r.ReadU32()
		if err != nil {
			return err
		}
		if globals[idx].Mutable {
			return fmt.Errorf("const expr: global %d is mutable", idx)
		}
		got = globals[idx].Type
	}
	if !got.isSubtypeOf(want) {
		return fmt.Errorf("const expr: a value of the type %v, not %v", got, want)
	}
	return nil
}

func (t TableType) validate() error {
	if !t.ElemType.isAbstractRef() {
		return fmt.Errorf("elements of the type %v", t.ElemType)
	}
	if t.Limits.Shared {
		return errors.New("a table cannot be shared")
	}
	if t.Limits.Is64 {
		return t.Limits.validate(math.MaxUint64)
	}
	return t.Limits.validate(math.MaxUint32)
}

func (t MemoryType) validate() error {
	if t.Limits.Shared && !t.Limits.HasMax {
		return errors.New("a shared memory without a maximum")
	}
	if t.Is64 {
		return t.Limits.validate(1 << 48)
	}
	return t.Limits.validate(1 << 16)
}

// validate returns an error if the limits are not in order or above most.
func (l Limits) validate(most uint64) error {
	if l.Min > most || l.HasMax && l.Max > most {
		return fmt.Errorf("a size above %d", most)
	}
	if l.HasMax && l.Min > l.Max {
		return fmt.Errorf("the minimum %d is above the maximum %d", l.Min, l.Max)
	}
	return nil
}

// addrType returns the type of the addresses of a memory, or the indexes of a
// table, with these limits.
func (l Limits) addrType() ValType {
	if l.Is64 {
		return ValI64
	}
	return ValI32
}
