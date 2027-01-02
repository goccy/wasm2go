package wasm

import (
	"fmt"
	"slices"
)

// ValType is a wasm value type.
type ValType byte

const (
	ValI32       ValType = 0x7f
	ValI64       ValType = 0x7e
	ValF32       ValType = 0x7d
	ValF64       ValType = 0x7c
	ValV128      ValType = 0x7b
	ValFuncref   ValType = 0x70
	ValExternref ValType = 0x6f
	ValExnref    ValType = 0x69
)

func (v ValType) String() string {
	switch v {
	case ValI32:
		return "i32"
	case ValI64:
		return "i64"
	case ValF32:
		return "f32"
	case ValF64:
		return "f64"
	case ValV128:
		return "v128"
	case ValFuncref:
		return "funcref"
	case ValExternref:
		return "externref"
	case ValExnref:
		return "exnref"
	}
	if v&nonNull != 0 {
		return fmt.Sprintf("non-null %v", v&^nonNull)
	}
	return fmt.Sprintf("0x%02x", byte(v))
}

// IsRef reports whether v is the type of a reference.
func (v ValType) IsRef() bool { return (v &^ nonNull).isAbstractRef() || v.IsTypedRef() }

// nonNull is the bit that makes the type of a reference that cannot be null,
// such as (ref func), of the one that can: funcref. Only the validation has such
// types (see forgetNonNull).
const nonNull ValType = 0x80

// The other types of references. The translation does not support a value of
// them, but a valid module can have them where it needs none.
const (
	valArrayref      ValType = 0x6a
	valStructref     ValType = 0x6b
	valI31ref        ValType = 0x6c
	valEqref         ValType = 0x6d
	valAnyref        ValType = 0x6e
	valNullref       ValType = 0x71 // of these five types
	valNullexternref ValType = 0x72
	valNullfuncref   ValType = 0x73
	valNullexnref    ValType = 0x74

	valRef     ValType = 0x64 // a typed reference: the heap type follows
	valRefNull ValType = 0x63
)

// isNumber reports whether v is the type of a number or a vector.
func (v ValType) isNumber() bool { return ValV128 <= v && v <= ValI32 }

// isAbstractRef reports whether v is the type of a reference that names no type
// of the module.
func (v ValType) isAbstractRef() bool { return ValExnref <= v && v <= valNullexnref }

// IsTypedRef reports whether v is the type of a typed reference, one to a type
// of the module, of which it is only the kind.
func (v ValType) IsTypedRef() bool { return v == valRef || v == valRefNull }

// hasDefault reports whether a local of the type v has a value from the start.
func (v ValType) hasDefault() bool { return v != valRef && v&nonNull == 0 }

// isSubtypeOf reports whether a value of the type v is one of the type t, which
// is not known for a typed reference: any reference may be one.
func (v ValType) isSubtypeOf(t ValType) bool {
	if v.IsTypedRef() && t.IsRef() || t.IsTypedRef() && v.IsRef() {
		return true
	}
	if t&nonNull > v&nonNull {
		return false
	}
	v, t = v&^nonNull, t&^nonNull
	if v == t {
		return true
	}
	switch t {
	case ValFuncref:
		return v == valNullfuncref
	case ValExternref:
		return v == valNullexternref
	case ValExnref:
		return v == valNullexnref
	case valArrayref, valStructref, valI31ref:
		return v == valNullref
	case valEqref:
		return v == valArrayref || v == valStructref || v == valI31ref || v == valNullref
	case valAnyref:
		return v.isSubtypeOf(valEqref)
	}
	return false
}

// FuncType is a wasm function signature.
type FuncType struct {
	Params  []ValType
	Results []ValType
}

// key returns what is the same only for types that are the same but for the given
// bits of their parameters and results.
func (ft FuncType) key(except ValType) string {
	var b []byte
	for _, t := range slices.Concat(ft.Params, []ValType{0}, ft.Results) {
		b = append(b, byte(t&^except))
	}
	return string(b)
}

// Limits describes table or memory limits.
type Limits struct {
	Min    uint64
	Max    uint64
	HasMax bool
	Shared bool // threads proposal: memory declared shared (limits flag 0x02)
	Is64   bool // memory64 proposal: 64-bit index space (limits flag 0x04)
}

// TableType describes a table.
type TableType struct {
	ElemType ValType
	Limits   Limits
	// Shared is set by the translator, for a table that others than the
	// instance have as well: they can change it. It is no part of the binary,
	// unlike Limits.Shared.
	Shared bool
}

// TableSpace returns the module's table index space: the imported tables, then
// the defined ones.
func (m *Module) TableSpace() []TableType {
	var out []TableType
	for _, imp := range m.Imports {
		if imp.Kind == ImportTable {
			out = append(out, imp.Table)
		}
	}
	return append(out, m.Tables...)
}

// Memory64 reports whether the module's memory (defined or imported)
// uses the memory64 proposal's 64-bit index space.
func (m *Module) Memory64() bool {
	for _, mem := range m.Memories {
		if mem.Is64 {
			return true
		}
	}
	for _, imp := range m.Imports {
		if imp.Kind == ImportMemory && imp.Memory.Is64 {
			return true
		}
	}
	return false
}

// MemorySpace returns the module's memory index space: the imported
// memories in import order, then the defined ones. An imported memory
// is backed by the embedder (the generated constructors take or
// allocate it), and the translated code addresses it exactly like a
// defined one.
func (m *Module) MemorySpace() []MemoryType {
	var out []MemoryType
	for _, imp := range m.Imports {
		if imp.Kind == ImportMemory {
			out = append(out, imp.Memory)
		}
	}
	return append(out, m.Memories...)
}

// MemoryType describes a memory.
type MemoryType struct {
	Limits Limits
	Is64   bool
}

// GlobalType describes a global's type and mutability.
type GlobalType struct {
	Type    ValType
	Mutable bool
}

// ImportKind selects the kind of an import.
type ImportKind byte

const (
	ImportFunc   ImportKind = 0x00
	ImportTable  ImportKind = 0x01
	ImportMemory ImportKind = 0x02
	ImportGlobal ImportKind = 0x03
	ImportTag    ImportKind = 0x04
)

// Import is a single import entry.
type Import struct {
	Module  string
	Name    string
	Kind    ImportKind
	TypeIdx uint32     // for ImportFunc
	Table   TableType  // for ImportTable
	Memory  MemoryType // for ImportMemory
	Global  GlobalType // for ImportGlobal
	Tag     Tag        // for ImportTag
}

// Tag is an exception-handling tag (section 13 / tag import). The
// exception-handling proposal models each `throw`able exception as a tag whose
// operand types are given by a function type (params = operands, results
// empty). Attribute is 0x00 for exceptions.
type Tag struct {
	Attribute byte
	TypeIdx   uint32 // index into Types; params are the exception's operand types
	// Shared is set by the translator, for a tag that others than the instance
	// have: an imported one, or one that an accessor returns.
	Shared bool
}

// TagSpace returns the module's tag index space: the imported tags, then the
// defined ones.
func (m *Module) TagSpace() []Tag {
	var out []Tag
	for _, imp := range m.Imports {
		if imp.Kind == ImportTag {
			out = append(out, imp.Tag)
		}
	}
	return append(out, m.Tags...)
}

// SharesTags reports whether others than the instance have one of its tags, so
// that it can have exceptions in common with them.
func (m *Module) SharesTags() bool {
	return slices.ContainsFunc(m.TagSpace(), func(tag Tag) bool { return tag.Shared })
}

// ExportKind selects the kind of an export.
type ExportKind byte

const (
	ExportFunc   ExportKind = 0x00
	ExportTable  ExportKind = 0x01
	ExportMemory ExportKind = 0x02
	ExportGlobal ExportKind = 0x03
	ExportTag    ExportKind = 0x04
)

// Export is a single export entry.
type Export struct {
	Name  string
	Kind  ExportKind
	Index uint32
}

// Global is a defined global with an init expression.
type Global struct {
	Type GlobalType
	Init []byte // raw init expression bytes (terminating 0x0b included)
}

// InitFunc returns the index of the function that g refers to initially, if it
// refers to one.
func (g Global) InitFunc() (uint32, bool) { return constFunc(g.Init) }

// constFunc returns the index of the function that the constant expression expr
// refers to, if it refers to one.
func constFunc(expr []byte) (uint32, bool) {
	r := NewInstrReader(expr)
	if op, err := r.ReadByte(); err != nil || op != OpRefFunc {
		return 0, false
	}
	idx, err := r.ReadU32()
	return idx, err == nil
}

// constGlobal returns the index of the global whose value is that of the
// constant expression expr, if it is no other value.
func constGlobal(expr []byte) (uint32, bool) {
	r := NewInstrReader(expr)
	if op, err := r.ReadByte(); err != nil || op != OpGlobalGet {
		return 0, false
	}
	idx, err := r.ReadU32()
	return idx, err == nil && r.Pos() == len(expr)-1
}

// ReadsGlobal reports whether the constant expression expr of a module, or none,
// reads a global: one that is imported, or that is defined with an expression
// that reads one. Its value is not known then, and otherwise it is a single
// instruction (see readConstExpr).
func ReadsGlobal(expr []byte) bool {
	r := NewInstrReader(expr)
	op, err := r.ReadByte()
	return err == nil && (op == OpGlobalGet || r.SkipImmediates(op) != nil || r.Pos() < len(expr)-1)
}

// Function is a defined wasm function. Body is the raw bytes of the function's
// "code" entry: locals declarations followed by the instruction stream and the
// terminating 0x0b. Codegen decodes on demand.
type Function struct {
	TypeIdx uint32
	Offset  uint32 // where Body begins in the contents of the code section
	Body    []byte
}

// ElementSegment is a wasm element segment. An active one is copied to a table
// when the module is instantiated, and has no elements after that. A passive
// one waits for table.init and elem.drop. A declarative one only names
// functions for ref.func: it is a passive one without elements here.
//
// An active one whose place is only known when the module is instantiated, or
// that does not fit its table, is a passive one with an Offset: the constructor
// copies it there, or traps, and drops it.
type ElementSegment struct {
	Passive  bool
	TableIdx uint32   // of a segment with an offset
	Offset   []byte   // raw const-expr including terminating 0x0b, or nil
	ElemType ValType  // of its elements
	FuncIdxs []uint32 // the functions its elements refer to; NullElem for null, or a global (see ElemGlobal)
}

// Late reports whether the constructor copies the passive segment s.
func (s ElementSegment) Late() bool { return s.Passive && s.Offset != nil }

// NullElem stands for a null reference in ElementSegment.FuncIdxs.
const NullElem = ^uint32(0)

// firstGlobalElem stands for the reference in the global 0 in
// ElementSegment.FuncIdxs, and the numbers after it for those in the next ones.
// A section has no room for as many functions or globals.
const firstGlobalElem = 1 << 31

// ElemGlobal returns the index of the global whose value the element elem of
// ElementSegment.FuncIdxs is, if it is one. That value is not known before the
// module is instantiated.
func ElemGlobal(elem uint32) (idx uint32, ok bool) {
	return elem - firstGlobalElem, elem >= firstGlobalElem && elem != NullElem
}

// ReadsGlobals reports whether an element of s is the value of a global.
func (s ElementSegment) ReadsGlobals() bool {
	return slices.ContainsFunc(s.FuncIdxs, func(elem uint32) bool {
		_, ok := ElemGlobal(elem)
		return ok
	})
}

// ForInit returns the elements that table.init finds in the segment until
// elem.drop, like FuncIdxs.
func (s ElementSegment) ForInit() []uint32 {
	if !s.Passive {
		return nil
	}
	return s.FuncIdxs
}

// DataSegment is a wasm data segment.
type DataSegment struct {
	MemIdx uint32
	Offset []byte // raw const-expr including terminating 0x0b, or nil
	Bytes  []byte
	// Passive segments (flag 0x01) have no offset, but for those that the
	// constructor copies (see ElementSegment): they sit inert until a
	// memory.init copies from them (data.drop then discards them). LLVM emits
	// ALL data passive for shared-memory builds — the threads proposal forbids
	// active segments re-initializing memory on every thread's instantiation —
	// and initializes exactly once from a __wasm_init_memory start function.
	Passive bool
}

// Late reports whether the constructor copies the passive segment s.
func (s DataSegment) Late() bool { return s.Passive && s.Offset != nil }

// Module is the parsed in-memory representation of a wasm binary.
type Module struct {
	Types     []FuncType
	Imports   []Import
	Functions []Function
	Tables    []TableType
	Memories  []MemoryType
	Globals   []Global
	Exports   []Export
	Start     *uint32
	Elements  []ElementSegment
	DataCount *uint32 // the number of Datas that code can refer to; nil if the module does not state it
	Datas     []DataSegment
	Tags      []Tag // defined tags (section 13); tag index space is imported tags then these

	// DWARF has the contents of the module's DWARF sections, by name. It is
	// nil unless ParseDWARF read the module.
	DWARF map[string][]byte

	// Convenience: number of imported funcs (= count of Imports with Kind==ImportFunc).
	// Function index space is [imported funcs ...] then Functions[i].
	NumImportedFuncs   uint32
	NumImportedTables  uint32
	NumImportedMems    uint32
	NumImportedGlobals uint32
	NumImportedTags    uint32
}

// FuncImport returns the import of the function at the given function
// index, which counts the function imports only (imports of other kinds may
// come between them); ok is false when the index is not an imported
// function's.
func (m *Module) FuncImport(idx uint32) (imp Import, ok bool) {
	if idx >= m.NumImportedFuncs {
		return Import{}, false
	}
	return m.importAt(ImportFunc, idx)
}

// GlobalImport returns the import of the global at the given global index; ok
// is false when the index is not an imported global's.
func (m *Module) GlobalImport(idx uint32) (imp Import, ok bool) {
	return m.importAt(ImportGlobal, idx)
}

// globalType returns the type of the global at the given global index, which the
// module has.
func (m *Module) globalType(idx uint32) GlobalType {
	if imp, ok := m.GlobalImport(idx); ok {
		return imp.Global
	}
	return m.Globals[idx-m.NumImportedGlobals].Type
}

// TableImport returns the import of the table at the given table index; ok is
// false when the index is not an imported table's.
func (m *Module) TableImport(idx uint32) (imp Import, ok bool) {
	return m.importAt(ImportTable, idx)
}

// importAt returns the import that has idx imports of its kind before it.
func (m *Module) importAt(kind ImportKind, idx uint32) (imp Import, ok bool) {
	for _, imp := range m.Imports {
		if imp.Kind != kind {
			continue
		}
		if idx == 0 {
			return imp, true
		}
		idx--
	}
	return Import{}, false
}

// FuncTypeOf returns the function type at the given function index, accounting
// for imported functions.
func (m *Module) FuncTypeOf(idx uint32) FuncType {
	if imp, ok := m.FuncImport(idx); ok {
		return m.Types[imp.TypeIdx]
	}
	return m.Types[m.Functions[idx-m.NumImportedFuncs].TypeIdx]
}
