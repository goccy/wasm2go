package wasm

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// maxSectionPayload caps the total bytes any single wasm section can
// declare. The wasm spec permits sizes up to 4 GiB minus one, but
// every section we actually accept (types, code, data, ...) fits
// well below 256 MiB in practice; refusing larger payloads up front
// blocks a maliciously-crafted u32 LEB128 from making the parser
// allocate or read multi-gigabyte buffers before failing on a
// downstream invariant.
const maxSectionPayload = 1 << 28 // 256 MiB

// maxVectorLen caps the count field of any vec(...) in a section
// payload. Tied to maxSectionPayload — a vector that big could not
// fit in a single section even if every element were one byte.
const maxVectorLen = maxSectionPayload

// maxFuncTypeLen caps the number of the parameters of a function type, and of
// its results. It is the limit that the WebAssembly JavaScript Interface sets,
// so that no engine of a browser takes more. It bounds the validation, where an
// instruction can take and give as many operands.
const maxFuncTypeLen = 1000

// maxFunctionBody caps the byte size of a single function body in the
// code section. The largest real-world wasm function (LLVM IR bundles,
// generated SQL parsers) is far under 32 MiB; this guard blocks a
// crafted LEB128 size field from forcing a multi-gigabyte allocation
// before io.ReadFull would have truncated.
const maxFunctionBody = 1 << 25 // 32 MiB

// sectionOrder holds the ids of the sections in the order in which a module
// has them, each at most once: a section refers to what the ones before it
// define. Custom sections, with the id 0, may stand anywhere.
var sectionOrder = []byte{1, 2, 3, 4, 5, 13, 6, 7, 8, 9, 12, 10, 11}

// Parse reads a WebAssembly binary from r and returns the parsed Module.
// Function bodies are kept as raw byte slices.
func Parse(r io.Reader) (*Module, error) { return parse(r, &Module{}) }

// ParseDWARF is Parse that keeps the DWARF sections of the module, which can
// be many times larger than its code, in Module.DWARF.
func ParseDWARF(r io.Reader) (*Module, error) { return parse(r, &Module{DWARF: map[string][]byte{}}) }

func parse(r io.Reader, m *Module) (*Module, error) {
	br := &readerAt{r: bufio.NewReader(r)}
	if err := readHeader(br); err != nil {
		return nil, err
	}
	order := sectionOrder
	for {
		id, err := br.ReadByte()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if i := bytes.IndexByte(order, id); i >= 0 {
			order = order[i+1:]
		} else if slices.Contains(sectionOrder, id) {
			return nil, fmt.Errorf("section %d is out of order", id)
		}
		size, err := readU32(br)
		if err != nil {
			return nil, fmt.Errorf("section %d: read size: %w", id, err)
		}
		if size > maxSectionPayload {
			return nil, fmt.Errorf("section %d: payload size %d exceeds %d-byte safety cap", id, size, maxSectionPayload)
		}
		raw := make([]byte, size)
		if _, err := io.ReadFull(br, raw); err != nil {
			return nil, fmt.Errorf("section %d: read payload: %w", id, err)
		}
		sr := bytes.NewReader(raw)
		if err := parseSection(m, id, sr, raw); err != nil {
			return nil, fmt.Errorf("section %d: %w", id, err)
		}
		if id != 0 && sr.Len() != 0 {
			return nil, fmt.Errorf("section %d: %d bytes are left after its contents", id, sr.Len())
		}
	}
	// The translation has no notion of the memory an instruction names.
	if n := len(m.MemorySpace()); n > 1 {
		return nil, fmt.Errorf("the module has %d memories; only one is supported", n)
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	m.markLateSegments()
	return m, nil
}

// markLateSegments makes a segment passive whose place depends on an imported
// global, and the active ones that follow it: it may overlap them, and the last
// one counts. So it does with elements that do not fit their table: the
// constructor traps when it copies them.
func (m *Module) markLateSegments() {
	late := false
	for i := range m.Elements {
		seg := &m.Elements[i]
		late = late || ReadsGlobal(seg.Offset) || !m.fitsTable(*seg)
		seg.Passive = seg.Passive || late
	}
	late = false
	for i := range m.Datas {
		seg := &m.Datas[i]
		late = late || ReadsGlobal(seg.Offset)
		seg.Passive = seg.Passive || late
	}
}

// fitsTable reports whether the elements of s, if it is active, are within
// their table. A module with elements in a table that it does not define is
// refused later.
func (m *Module) fitsTable(s ElementSegment) bool {
	if s.Passive || m.UsableTable(s.TableIdx) != nil {
		return true
	}
	table := m.Tables[s.TableIdx-m.NumImportedTables].Limits
	off, err := NewInstrReader(s.Offset[1:]).ReadS64()
	at, n := uint64(off), uint64(len(s.FuncIdxs))
	if !table.Is64 {
		at = uint64(uint32(off))
	}
	return err == nil && at <= table.Min && n <= table.Min-at
}

func readHeader(r byteReader) error {
	var hdr [8]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return fmt.Errorf("read header: %w", err)
	}
	if hdr[0] != 0x00 || hdr[1] != 0x61 || hdr[2] != 0x73 || hdr[3] != 0x6d {
		return fmt.Errorf("not a wasm binary (bad magic % x)", hdr[:4])
	}
	if hdr[4] != 0x01 || hdr[5] != 0x00 || hdr[6] != 0x00 || hdr[7] != 0x00 {
		return fmt.Errorf("unsupported wasm version % x", hdr[4:])
	}
	return nil
}

func parseSection(m *Module, id byte, r *bytes.Reader, raw []byte) error {
	switch id {
	case 0:
		// Custom sections other than those of DWARF are ignored, and so are
		// malformed ones.
		if m.DWARF == nil {
			return nil
		}
		body := bytes.NewReader(raw)
		if name, err := readName(body); err == nil && strings.HasPrefix(name, ".debug_") && m.DWARF[name] == nil {
			m.DWARF[name] = raw[len(raw)-body.Len():]
		}
		return nil
	case 1:
		return parseTypeSection(m, r)
	case 2:
		return parseImportSection(m, r)
	case 3:
		return parseFunctionSection(m, r)
	case 4:
		return parseTableSection(m, r)
	case 5:
		return parseMemorySection(m, r)
	case 6:
		return parseGlobalSection(m, r)
	case 7:
		return parseExportSection(m, r)
	case 8:
		idx, err := readU32(r)
		if err != nil {
			return err
		}
		m.Start = &idx
		return nil
	case 9:
		return parseElementSection(m, r)
	case 10:
		return parseCodeSection(m, r)
	case 11:
		return parseDataSection(m, r)
	case 12:
		// DataCount: just a u32; we don't need it because we read the data section directly.
		_, err := readU32(r)
		return err
	case 13:
		return parseTagSection(m, r)
	default:
		return fmt.Errorf("unknown section id %d", id)
	}
}

func parseTypeSection(m *Module, r byteReader) error {
	n, err := readU32(r)
	if err != nil {
		return err
	}
	if n > maxVectorLen {
		return fmt.Errorf("type section: count %d exceeds %d-element cap", n, maxVectorLen)
	}
	for i := uint32(0); i < n; i++ {
		m.Types = append(m.Types, FuncType{}) // which can refer to itself
		tag, err := r.ReadByte()
		if err != nil {
			return err
		}
		if tag != 0x60 {
			return fmt.Errorf("type[%d]: bad tag 0x%02x (want 0x60)", i, tag)
		}
		ft, err := m.readFuncType(r)
		if err != nil {
			return fmt.Errorf("type[%d]: %w", i, err)
		}
		m.Types[i] = ft
	}
	return nil
}

func (m *Module) readFuncType(r byteReader) (FuncType, error) {
	np, err := readU32(r)
	if err != nil {
		return FuncType{}, err
	}
	if np > maxFuncTypeLen {
		return FuncType{}, fmt.Errorf("functype params count %d exceeds %d-element cap", np, maxFuncTypeLen)
	}
	params := make([]ValType, np)
	for i := uint32(0); i < np; i++ {
		if params[i], err = m.readValType(r); err != nil {
			return FuncType{}, err
		}
	}
	nr, err := readU32(r)
	if err != nil {
		return FuncType{}, err
	}
	if nr > maxFuncTypeLen {
		return FuncType{}, fmt.Errorf("functype results count %d exceeds %d-element cap", nr, maxFuncTypeLen)
	}
	results := make([]ValType, nr)
	for i := uint32(0); i < nr; i++ {
		if results[i], err = m.readValType(r); err != nil {
			return FuncType{}, err
		}
	}
	return FuncType{Params: params, Results: results}, nil
}

// readValType reads the type of a value. Of a typed reference, which is not
// supported but which a function type that nothing uses may have, it returns the
// kind alone.
func (m *Module) readValType(r io.ByteReader) (ValType, error) {
	b, err := r.ReadByte()
	if err != nil {
		return 0, err
	}
	t := ValType(b)
	if t.IsTypedRef() {
		_, err = m.readHeapType(r)
	} else if !t.isNumber() && !t.isAbstractRef() {
		err = fmt.Errorf("unknown type %v", t)
	}
	return t, err
}

// readHeapType reads what a reference refers to, and returns the type of all
// references to things of that kind.
func (m *Module) readHeapType(r io.ByteReader) (ValType, error) {
	heap, err := readS64Bits(r, 33)
	if err != nil {
		return 0, err
	}
	if heap >= 0 { // the index of a type, which is one of functions
		return ValFuncref, has("type", uint32(heap), len(m.Types))
	}
	t := ValType(heap & 0x7f)
	if heap < -0x40 || !t.isAbstractRef() {
		return 0, fmt.Errorf("unknown heap type %d", heap)
	}
	return t, nil
}

func readLimits(r byteReader) (Limits, error) {
	flags, err := r.ReadByte()
	if err != nil {
		return Limits{}, err
	}
	if flags > 0x07 {
		return Limits{}, fmt.Errorf("limits: unknown flags 0x%02x", flags)
	}
	min, err := readU64(r)
	if err != nil {
		return Limits{}, err
	}
	lim := Limits{Min: min}
	if flags&0x02 != 0 {
		// Threads proposal: shared memories must also declare a maximum.
		lim.Shared = true
	}
	if flags&0x04 != 0 {
		// Memory64 proposal: the memory is indexed by i64 addresses.
		lim.Is64 = true
	}
	if flags&0x01 != 0 {
		max, err := readU64(r)
		if err != nil {
			return Limits{}, err
		}
		lim.Max = max
		lim.HasMax = true
	}
	return lim, nil
}

func parseImportSection(m *Module, r byteReader) error {
	n, err := readU32(r)
	if err != nil {
		return err
	}
	if n > maxVectorLen {
		return fmt.Errorf("import section: count %d exceeds %d-element cap", n, maxVectorLen)
	}
	m.Imports = make([]Import, n)
	for i := uint32(0); i < n; i++ {
		mod, err := readName(r)
		if err != nil {
			return fmt.Errorf("import[%d] module: %w", i, err)
		}
		name, err := readName(r)
		if err != nil {
			return fmt.Errorf("import[%d] name: %w", i, err)
		}
		kind, err := r.ReadByte()
		if err != nil {
			return err
		}
		imp := Import{Module: mod, Name: name, Kind: ImportKind(kind)}
		switch ImportKind(kind) {
		case ImportFunc:
			imp.TypeIdx, err = readU32(r)
			if err != nil {
				return err
			}
		case ImportTable:
			if imp.Table, err = m.readTableType(r); err != nil {
				return fmt.Errorf("import[%d]: %w", i, err)
			}
		case ImportMemory:
			lim, err := readLimits(r)
			if err != nil {
				return err
			}
			imp.Memory = MemoryType{Limits: lim, Is64: lim.Is64}
		case ImportGlobal:
			if imp.Global, err = m.readGlobalType(r); err != nil {
				return fmt.Errorf("import[%d]: %w", i, err)
			}
		case ImportTag:
			attr, err := r.ReadByte()
			if err != nil {
				return err
			}
			ti, err := readU32(r)
			if err != nil {
				return err
			}
			imp.Tag = Tag{Attribute: attr, TypeIdx: ti}
		default:
			return fmt.Errorf("import[%d]: unknown kind 0x%02x", i, kind)
		}
		m.Imports[i] = imp
	}
	// The later sections number what they define after the imports.
	for _, imp := range m.Imports {
		switch imp.Kind {
		case ImportFunc:
			m.NumImportedFuncs++
		case ImportTable:
			m.NumImportedTables++
		case ImportMemory:
			m.NumImportedMems++
		case ImportGlobal:
			m.NumImportedGlobals++
		case ImportTag:
			m.NumImportedTags++
		}
	}
	return nil
}

// parseTagSection parses the tag section (id 13) of the exception-handling
// proposal: a vec of tags, each an attribute byte (0x00 = exception) followed
// by a type index whose params are the exception's operand types.
func parseTagSection(m *Module, r byteReader) error {
	n, err := readU32(r)
	if err != nil {
		return err
	}
	if n > maxVectorLen {
		return fmt.Errorf("tag section: count %d exceeds %d-element cap", n, maxVectorLen)
	}
	m.Tags = make([]Tag, n)
	for i := uint32(0); i < n; i++ {
		attr, err := r.ReadByte()
		if err != nil {
			return fmt.Errorf("tag[%d] attribute: %w", i, err)
		}
		ti, err := readU32(r)
		if err != nil {
			return fmt.Errorf("tag[%d] type index: %w", i, err)
		}
		m.Tags[i] = Tag{Attribute: attr, TypeIdx: ti}
	}
	return nil
}

func parseFunctionSection(m *Module, r byteReader) error {
	n, err := readU32(r)
	if err != nil {
		return err
	}
	if n > maxVectorLen {
		return fmt.Errorf("function section: count %d exceeds %d-element cap", n, maxVectorLen)
	}
	m.Functions = make([]Function, n)
	for i := uint32(0); i < n; i++ {
		ti, err := readU32(r)
		if err != nil {
			return err
		}
		m.Functions[i].TypeIdx = ti
	}
	return nil
}

func parseTableSection(m *Module, r byteReader) error {
	n, err := readU32(r)
	if err != nil {
		return err
	}
	if n > maxVectorLen {
		return fmt.Errorf("table section: count %d exceeds %d-element cap", n, maxVectorLen)
	}
	m.Tables = make([]TableType, n)
	for i := uint32(0); i < n; i++ {
		if m.Tables[i], err = m.readTableType(r); err != nil {
			return fmt.Errorf("table[%d]: %w", i, err)
		}
	}
	return nil
}

func (m *Module) readTableType(r byteReader) (TableType, error) {
	et, err := m.readValType(r)
	if et == 0x40 {
		return TableType{}, errors.New("an initial value of the elements is not supported")
	}
	if err != nil {
		return TableType{}, err
	}
	lim, err := readLimits(r)
	return TableType{ElemType: et, Limits: lim}, err
}

func parseMemorySection(m *Module, r byteReader) error {
	n, err := readU32(r)
	if err != nil {
		return err
	}
	if n > maxVectorLen {
		return fmt.Errorf("memory section: count %d exceeds %d-element cap", n, maxVectorLen)
	}
	m.Memories = make([]MemoryType, n)
	for i := uint32(0); i < n; i++ {
		lim, err := readLimits(r)
		if err != nil {
			return err
		}
		m.Memories[i] = MemoryType{Limits: lim, Is64: lim.Is64}
	}
	return nil
}

func parseGlobalSection(m *Module, r byteReader) error {
	n, err := readU32(r)
	if err != nil {
		return err
	}
	if n > maxVectorLen {
		return fmt.Errorf("global section: count %d exceeds %d-element cap", n, maxVectorLen)
	}
	m.Globals = make([]Global, 0, n)
	for i := uint32(0); i < n; i++ {
		typ, err := m.readGlobalType(r)
		if err != nil {
			return fmt.Errorf("global[%d]: %w", i, err)
		}
		if typ.Type.IsTypedRef() {
			return fmt.Errorf("global[%d]: a typed reference is not supported", i)
		}
		expr, err := readConstExpr(m, r)
		if err != nil {
			return fmt.Errorf("global[%d] init: %w", i, err)
		}
		switch typ.Type { // nothing can read a global of another type of reference
		case ValFuncref, ValExternref, ValExnref:
			if expr[0] == OpGlobalGet {
				return fmt.Errorf("global[%d] init: a reference of an imported global is not supported", i)
			}
		}
		m.Globals = append(m.Globals, Global{Type: typ, Init: expr})
	}
	return nil
}

func (m *Module) readGlobalType(r byteReader) (GlobalType, error) {
	t, err := m.readValType(r)
	if err != nil {
		return GlobalType{}, err
	}
	mut, err := r.ReadByte()
	if mut > 1 {
		return GlobalType{}, fmt.Errorf("unknown mutability 0x%02x", mut)
	}
	return GlobalType{Type: t, Mutable: mut == 1}, err
}

func parseExportSection(m *Module, r byteReader) error {
	n, err := readU32(r)
	if err != nil {
		return err
	}
	if n > maxVectorLen {
		return fmt.Errorf("export section: count %d exceeds %d-element cap", n, maxVectorLen)
	}
	m.Exports = make([]Export, n)
	for i := uint32(0); i < n; i++ {
		name, err := readName(r)
		if err != nil {
			return err
		}
		kind, err := r.ReadByte()
		if err != nil {
			return err
		}
		idx, err := readU32(r)
		if err != nil {
			return err
		}
		m.Exports[i] = Export{Name: name, Kind: ExportKind(kind), Index: idx}
	}
	return nil
}

func parseElementSection(m *Module, r byteReader) error {
	n, err := readU32(r)
	if err != nil {
		return err
	}
	if n > maxVectorLen {
		return fmt.Errorf("element section: count %d exceeds %d-element cap", n, maxVectorLen)
	}
	m.Elements = make([]ElementSegment, n)
	for i := range m.Elements {
		if m.Elements[i], err = readElementSegment(m, r); err != nil {
			return fmt.Errorf("element[%d]: %w", i, err)
		}
	}
	return nil
}

// readElementSegment reads an element segment. It starts with flags:
//
//	bit 0: the segment is not active, but passive or, with bit 1, declarative
//	bit 1: an active segment names its table
//	bit 2: the elements are constant expressions, not indexes of functions
//
// A segment with bit 0 or bit 1 says what its elements are.
func readElementSegment(m *Module, r byteReader) (ElementSegment, error) {
	var seg ElementSegment
	flags, err := readU32(r)
	if err != nil {
		return seg, err
	}
	if flags > 7 {
		return seg, fmt.Errorf("unsupported flags 0x%02x", flags)
	}
	exprs := flags&4 != 0
	seg.Passive = flags&1 != 0
	if flags&3 == 2 {
		if seg.TableIdx, err = readU32(r); err != nil {
			return seg, err
		}
	}
	if !seg.Passive {
		if seg.Offset, err = readConstExpr(m, r); err != nil {
			return seg, fmt.Errorf("offset: %w", err)
		}
	}
	seg.ElemType = ValFuncref
	if flags&3 != 0 {
		kind, err := r.ReadByte()
		if err != nil {
			return seg, err
		}
		if t := ValType(kind); exprs && t != ValFuncref && t != ValExternref || !exprs && kind != 0 {
			return seg, fmt.Errorf("unsupported kind of elements 0x%02x", kind)
		}
		if exprs {
			seg.ElemType = ValType(kind)
		}
	}
	n, err := readU32(r)
	if err != nil {
		return seg, err
	}
	if n > maxVectorLen {
		return seg, fmt.Errorf("count %d exceeds %d-element cap", n, maxVectorLen)
	}
	seg.FuncIdxs = make([]uint32, n)
	for i := range seg.FuncIdxs {
		if seg.FuncIdxs[i], err = readElement(m, r, seg.ElemType, exprs); err != nil {
			return seg, fmt.Errorf("[%d]: %w", i, err)
		}
	}
	if flags&3 == 3 {
		seg.FuncIdxs = nil
	}
	return seg, nil
}

// readElement reads an element of the type t, a constant expression if isExpr
// and the index of a function if not. It returns the index of the function that
// the element refers to, or NullElem.
func readElement(m *Module, r byteReader, t ValType, isExpr bool) (uint32, error) {
	if !isExpr {
		fn, err := readU32(r)
		if err != nil {
			return 0, err
		}
		return fn, has("function", fn, int(m.NumImportedFuncs)+len(m.Functions))
	}
	expr, err := readConstExpr(m, r)
	if err != nil {
		return 0, err
	}
	if ReadsGlobal(expr) {
		return 0, fmt.Errorf("a reference of an imported global is not supported")
	}
	got, elem := ValFuncref, uint32(NullElem)
	switch expr[0] {
	case OpRefFunc:
		elem, _ = constFunc(expr)
		if err := has("function", elem, int(m.NumImportedFuncs)+len(m.Functions)); err != nil {
			return 0, err
		}
	case OpRefNull:
		got = ValType(expr[1])
	default:
		return 0, fmt.Errorf("opcode 0x%02x does not give a reference", expr[0])
	}
	if !got.isSubtypeOf(t) {
		return 0, fmt.Errorf("a reference of the type %v, not %v", got, t)
	}
	return elem, nil
}

func parseCodeSection(m *Module, r *bytes.Reader) error {
	n, err := readU32(r)
	if err != nil {
		return err
	}
	if int(n) != len(m.Functions) {
		return fmt.Errorf("code section count %d != function section count %d", n, len(m.Functions))
	}
	for i := uint32(0); i < n; i++ {
		size, err := readU32(r)
		if err != nil {
			return err
		}
		if size > maxFunctionBody {
			return fmt.Errorf("code[%d]: body size %d exceeds %d-byte cap", i, size, maxFunctionBody)
		}
		m.Functions[i].Offset = uint32(int(r.Size()) - r.Len())
		body := make([]byte, size)
		if _, err := io.ReadFull(r, body); err != nil {
			return fmt.Errorf("code[%d]: %w", i, err)
		}
		m.Functions[i].Body = body
	}
	return nil
}

func parseDataSection(m *Module, r byteReader) error {
	n, err := readU32(r)
	if err != nil {
		return err
	}
	if n > maxVectorLen {
		return fmt.Errorf("data section: count %d exceeds %d-element cap", n, maxVectorLen)
	}
	m.Datas = make([]DataSegment, 0, n)
	for i := uint32(0); i < n; i++ {
		flag, err := readU32(r)
		if err != nil {
			return err
		}
		switch flag {
		case 0x00:
			// active, mem 0, offset, vec(byte)
			off, err := readConstExpr(m, r)
			if err != nil {
				return err
			}
			b, err := readByteVec(r)
			if err != nil {
				return err
			}
			m.Datas = append(m.Datas, DataSegment{MemIdx: 0, Offset: off, Bytes: b})
		case 0x01:
			// passive: vec(byte) only
			b, err := readByteVec(r)
			if err != nil {
				return err
			}
			m.Datas = append(m.Datas, DataSegment{Bytes: b, Passive: true})
		case 0x02:
			// active, memidx, offset, vec(byte)
			mi, err := readU32(r)
			if err != nil {
				return err
			}
			off, err := readConstExpr(m, r)
			if err != nil {
				return err
			}
			b, err := readByteVec(r)
			if err != nil {
				return err
			}
			m.Datas = append(m.Datas, DataSegment{MemIdx: mi, Offset: off, Bytes: b})
		default:
			return fmt.Errorf("data[%d]: unsupported flag 0x%02x", i, flag)
		}
	}
	return nil
}

// readConstExpr reads a constant expression of m. It returns the raw bytes, with
// the 0x0b end, of one that has the same value, and is the one instruction that
// gives it if the value is known: if it does not depend on an imported global.
// The globals it reads are immutable and were read before it.
func readConstExpr(m *Module, r byteReader) ([]byte, error) {
	var buf bytes.Buffer
	var stack []int // where the code of each operand begins
	unknown := -1   // where the last instruction whose value is not known begins
	for {
		op, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		at := buf.Len()
		buf.WriteByte(op)
		switch op {
		case OpEnd:
			if len(stack) != 1 {
				return nil, fmt.Errorf("const expr: %d results", len(stack))
			}
			return buf.Bytes(), nil
		case OpI32Add, OpI32Sub, OpI32Mul, OpI64Add, OpI64Sub, OpI64Mul:
			if len(stack) < 2 {
				return nil, fmt.Errorf("const expr: opcode 0x%02x with %d operands", op, len(stack))
			}
			x, y := stack[len(stack)-2], stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if unknown < x {
				code, err := foldConst(op, buf.Bytes()[x:y], buf.Bytes()[y:at])
				if err != nil {
					return nil, err
				}
				buf.Truncate(x)
				buf.Write(code)
			}
			continue
		case 0x41: // i32.const
			v, err := readS32(r)
			if err != nil {
				return nil, err
			}
			writeSLEB(&buf, int64(v))
		case 0x42: // i64.const
			v, err := readS64(r)
			if err != nil {
				return nil, err
			}
			writeSLEB(&buf, v)
		case 0x43: // f32.const
			var b [4]byte
			if _, err := io.ReadFull(r, b[:]); err != nil {
				return nil, err
			}
			buf.Write(b[:])
		case 0x44: // f64.const
			var b [8]byte
			if _, err := io.ReadFull(r, b[:]); err != nil {
				return nil, err
			}
			buf.Write(b[:])
		case OpPrefixFD:
			sub, err := readU32(r)
			if err != nil {
				return nil, err
			}
			if sub != 12 { // v128.const
				return nil, fmt.Errorf("const expr: unsupported vector opcode %d", sub)
			}
			var b [16]byte
			if _, err := io.ReadFull(r, b[:]); err != nil {
				return nil, err
			}
			writeULEB(&buf, uint64(sub))
			buf.Write(b[:])
		case 0x23: // global.get
			v, err := readU32(r)
			if err != nil {
				return nil, err
			}
			if v >= m.NumImportedGlobals {
				i := v - m.NumImportedGlobals
				if i >= uint32(len(m.Globals)) || m.Globals[i].Type.Mutable {
					return nil, fmt.Errorf("const expr: global %d is not an immutable one defined before", v)
				}
				if init := m.Globals[i].Init; !ReadsGlobal(init) {
					buf.Truncate(at)
					buf.Write(init[:len(init)-1])
					break
				}
			}
			unknown = at
			writeULEB(&buf, uint64(v))
		case 0xd0: // ref.null t
			t, err := m.readHeapType(r)
			if err != nil {
				return nil, fmt.Errorf("const expr: %w", err)
			}
			buf.WriteByte(byte(t))
		case 0xd2: // ref.func x
			v, err := readU32(r)
			if err != nil {
				return nil, err
			}
			writeULEB(&buf, uint64(v))
		default:
			return nil, fmt.Errorf("const expr: unsupported opcode 0x%02x", op)
		}
		stack = append(stack, at)
	}
}

// foldConst returns the constant instruction that gives what the integer
// operator op gives for the values of the instructions x and y.
func foldConst(op byte, x, y []byte) ([]byte, error) {
	constOp := OpI32Const
	if op >= OpI64Add {
		constOp = OpI64Const
	}
	var v [2]int64
	for i, code := range [][]byte{x, y} {
		if code[0] != constOp {
			return nil, fmt.Errorf("const expr: opcode 0x%02x of a value that opcode 0x%02x gives", op, code[0])
		}
		var err error
		if v[i], err = NewInstrReader(code[1:]).ReadS64(); err != nil {
			return nil, err
		}
	}
	n := v[0]
	switch op {
	case OpI32Add, OpI64Add:
		n += v[1]
	case OpI32Sub, OpI64Sub:
		n -= v[1]
	case OpI32Mul, OpI64Mul:
		n *= v[1]
	}
	if constOp == OpI32Const {
		n = int64(int32(n))
	}
	buf := bytes.NewBuffer([]byte{constOp})
	writeSLEB(buf, n)
	return buf.Bytes(), nil
}

func writeULEB(buf *bytes.Buffer, v uint64) {
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			b |= 0x80
		}
		buf.WriteByte(b)
		if v == 0 {
			return
		}
	}
}

func writeSLEB(buf *bytes.Buffer, v int64) {
	for {
		b := byte(v & 0x7f)
		v >>= 7
		// stop when the remaining bits and the sign bit of the byte agree.
		if (v == 0 && b&0x40 == 0) || (v == -1 && b&0x40 != 0) {
			buf.WriteByte(b)
			return
		}
		buf.WriteByte(b | 0x80)
	}
}

// readerAt wraps a Reader into both an io.Reader and io.ByteReader.
type readerAt struct {
	r interface {
		io.Reader
		io.ByteReader
	}
}

func (a *readerAt) Read(p []byte) (int, error) { return a.r.Read(p) }
func (a *readerAt) ReadByte() (byte, error)    { return a.r.ReadByte() }
