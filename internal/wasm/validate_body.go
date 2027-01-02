package wasm

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
)

// bodyValidator finds out whether the body of a function is valid, with the
// algorithm that the appendix of the specification describes: it follows the
// types of the operands on the stack. It lets some things pass that the
// specification refuses and that do no harm: a function that ref.func refers to
// and that nothing outside the functions names, segments of data without their
// count, integers of more bytes than they may have, a typed reference in the
// place of another reference (see isSubtypeOf), and the value of a global that can
// be null, but is not, for one that cannot. And it refuses an indirect call that
// the translation cannot make (see typesOfFunctions).
type bodyValidator struct {
	m      *validator
	r      *InstrReader
	mem    ValType           // of an address of the memory; 0 without a memory
	funcs  map[string]string // see typesOfFunctions
	locals []localRun
	isSet  map[uint32]bool // the locals without a default that have a value
	stack  []ValType       // unknown for an operand of any type
	frames []frame
	err    error // the first one: what follows it has no meaning
}

// typesOfFunctions returns the key of the types that the functions of m have, by
// the key without nonNull. It is "" where the types of two functions differ only
// in which references can be null. Go has one type for both (see forgetNonNull),
// so that an indirect call of the one as the other would not trap.
func (m *validator) typesOfFunctions() map[string]string {
	types := map[string]string{}
	for _, idx := range m.funcs {
		k, exact := m.Types[idx].key(nonNull), m.Types[idx].key(0)
		if other, ok := types[k]; ok && other != exact {
			exact = ""
		}
		types[k] = exact
	}
	return types
}

// localRun is a run of locals of the same type, which ends before end.
type localRun struct {
	end uint64
	typ ValType
}

// frame is an open block of the code, the function, or a constant expression.
type frame struct {
	op          byte // that opened it, or the clause of it; OpCall for the function, OpGlobalGet for a constant expression
	block       FuncType
	height      int      // of the stack below its operands
	unreachable bool     // the code after a branch, whose operands may be any
	set         []uint32 // the locals in isSet that it added: after its end they may have no value
}

// unknown is the type of an operand that code after a branch takes from
// nowhere.
const unknown ValType = 0

// validateBodies returns an error if the body of a function is not valid. The
// declarations of the module are.
func (m *validator) validateBodies() error {
	v := bodyValidator{m: m, funcs: m.typesOfFunctions(), isSet: map[uint32]bool{}}
	if len(m.mems) > 0 {
		v.mem = m.mems[0].Limits.addrType()
	}
	for i, fn := range m.Functions {
		if err := v.validate(fn); err != nil {
			return fmt.Errorf("function %d: %w", int(m.NumImportedFuncs)+i, err)
		}
	}
	return nil
}

func (v *bodyValidator) validate(fn Function) error {
	ft := v.m.Types[fn.TypeIdx]
	v.r = NewInstrReader(fn.Body)
	v.locals, v.stack, v.frames = v.locals[:0], v.stack[:0], v.frames[:0]
	v.open(OpCall, FuncType{Results: ft.Results})
	v.readLocals(ft.Params)
	return v.run()
}

func (v *bodyValidator) run() error {
	for v.err == nil && len(v.frames) > 0 {
		at := v.r.Pos()
		op := v.byte()
		if v.err == nil {
			v.instr(op)
		}
		if v.err != nil {
			return fmt.Errorf("opcode 0x%02x at byte %d: %w", op, at, v.err)
		}
	}
	if v.err == nil && !v.r.EOF() {
		return errors.New("code after the end of the function")
	}
	return v.err
}

func (v *bodyValidator) fail(err error) {
	if v.err == nil {
		v.err = err
	}
}

func (v *bodyValidator) failf(format string, args ...any) { v.fail(fmt.Errorf(format, args...)) }

func (v *bodyValidator) byte() byte {
	b, err := v.r.ReadByte()
	v.fail(err)
	return b
}

func (v *bodyValidator) u32() uint32 {
	n, err := v.r.ReadU32()
	v.fail(err)
	return n
}

func (v *bodyValidator) readLocals(params []ValType) {
	end := uint64(0)
	add := func(n uint32, t ValType) {
		if end += uint64(n); end > math.MaxUint32 {
			v.failf("more than %d locals", uint32(math.MaxUint32))
		}
		v.locals = append(v.locals, localRun{end, t})
	}
	for i, t := range params {
		add(1, t)
		v.noteSet(uint32(i), t)
	}
	for n := v.u32(); n > 0 && v.err == nil; n-- {
		add(v.u32(), v.valType())
	}
}

func (v *bodyValidator) valType() ValType {
	t, err := v.m.readValType(v.r)
	v.fail(err)
	return t
}

func (v *bodyValidator) local() (uint32, ValType) {
	idx := v.u32()
	i := sort.Search(len(v.locals), func(i int) bool { return v.locals[i].end > uint64(idx) })
	if i == len(v.locals) {
		v.failf("the function has no local %d", idx)
		return idx, unknown
	}
	return idx, v.locals[i].typ
}

// setLocal takes the value of a local from the stack, and returns its type.
func (v *bodyValidator) setLocal() ValType {
	idx, t := v.local()
	v.popType(t)
	v.noteSet(idx, t)
	return t
}

// noteSet notes that the local idx, which has the type t, has a value up to the
// end of the innermost block.
func (v *bodyValidator) noteSet(idx uint32, t ValType) {
	if t.hasDefault() || v.isSet[idx] {
		return
	}
	v.isSet[idx] = true
	f := &v.frames[len(v.frames)-1]
	f.set = append(f.set, idx)
}

func (v *bodyValidator) push(types ...ValType) { v.stack = append(v.stack, types...) }

// pop takes an operand of any type from the stack.
func (v *bodyValidator) pop() ValType {
	if v.err != nil {
		return unknown
	}
	f := v.frames[len(v.frames)-1]
	if len(v.stack) == f.height {
		if !f.unreachable {
			v.failf("an operand is missing")
		}
		return unknown
	}
	t := v.stack[len(v.stack)-1]
	v.stack = v.stack[:len(v.stack)-1]
	return t
}

// popType takes operands of these types from the stack, the last one first.
func (v *bodyValidator) popType(types ...ValType) {
	for _, want := range slices.Backward(types) {
		v.popOne(want)
	}
}

// popOne takes an operand of the type want from the stack and returns the type
// that it has there.
func (v *bodyValidator) popOne(want ValType) ValType {
	got := v.pop()
	if got != unknown && !got.isSubtypeOf(want) {
		v.failf("an operand of the type %v, not %v", got, want)
	}
	return got
}

// areSubtypes reports whether values of the types a are of the types b.
func areSubtypes(a, b []ValType) bool { return slices.EqualFunc(a, b, ValType.isSubtypeOf) }

func (v *bodyValidator) open(op byte, block FuncType) {
	v.frames = append(v.frames, frame{op: op, block: block, height: len(v.stack)})
	v.push(block.Params...)
}

// close ends the innermost block and returns it. Its results are off the
// stack.
func (v *bodyValidator) close() frame {
	f := v.frames[len(v.frames)-1]
	v.popType(f.block.Results...)
	if len(v.stack) != f.height {
		v.failf("%d operands are left at the end of a block", len(v.stack)-f.height)
	}
	for _, idx := range f.set {
		delete(v.isSet, idx)
	}
	v.frames = v.frames[:len(v.frames)-1]
	return f
}

// leave is for an instruction that does not go on to the next one.
func (v *bodyValidator) leave() {
	f := &v.frames[len(v.frames)-1]
	v.stack = v.stack[:min(len(v.stack), f.height)]
	f.unreachable = true
}

// frameAt returns the block that a label refers to.
func (v *bodyValidator) frameAt(label uint32) frame {
	if uint64(label) >= uint64(len(v.frames)) {
		v.failf("there is no label %d", label)
		return frame{}
	}
	return v.frames[len(v.frames)-1-int(label)]
}

// labelTypes returns the types of the operands that a branch to label takes.
func (v *bodyValidator) labelTypes(label uint32) []ValType {
	f := v.frameAt(label)
	if f.op == OpLoop {
		return f.block.Params
	}
	return f.block.Results
}

func (v *bodyValidator) blockType() FuncType {
	n, err := v.r.ReadS33()
	v.fail(err)
	switch {
	case v.err != nil || n == -0x40:
		return FuncType{}
	case n >= 0: // and below 1<<32
		return at(v, "type", uint32(n), v.m.Types)
	}
	t := ValType(n & 0x7f)
	if n < -0x40 || !t.isNumber() && !t.IsRef() {
		v.failf("unknown block type %d", n)
	}
	if t.IsTypedRef() {
		t, err = v.m.readRefType(v.r, t)
		v.fail(err)
	}
	return FuncType{Results: []ValType{t}}
}

// at returns the declaration with the index idx of those of a kind.
func at[T any](v *bodyValidator, kind string, idx uint32, all []T) (decl T) {
	v.fail(has(kind, idx, len(all)))
	if v.err != nil {
		return decl
	}
	return all[idx]
}

func (v *bodyValidator) funcAt(idx uint32) FuncType {
	return at(v, "type", at(v, "function", idx, v.m.funcs), v.m.Types)
}

func (v *bodyValidator) tableAt(idx uint32) TableType { return at(v, "table", idx, v.m.tables) }

// tagAt returns the types of the operands of a tag.
func (v *bodyValidator) tagAt(idx uint32) []ValType {
	return at(v, "type", at(v, "tag", idx, v.m.tags).TypeIdx, v.m.Types).Params
}

func (v *bodyValidator) elemAt(idx uint32) ValType {
	return at(v, "element segment", idx, v.m.Elements).ElemType
}

// memory reads the index of the memory that an instruction uses.
func (v *bodyValidator) memory() {
	if idx := v.u32(); idx != 0 {
		v.failf("the module has no memory %d", idx)
	}
	v.needMemory()
}

func (v *bodyValidator) needMemory() {
	if v.mem == 0 {
		v.failf("the module has no memory")
	}
}

// call takes the operands of a call and gives its results.
func (v *bodyValidator) call(ft FuncType, returns bool) {
	v.popType(ft.Params...)
	if !returns {
		v.push(ft.Results...)
		return
	}
	if want := v.frames[0].block.Results; !areSubtypes(ft.Results, want) {
		v.failf("a tail call with the results %v in a function with %v", ft.Results, want)
	}
	v.leave()
}

func (v *bodyValidator) callIndirect() FuncType {
	idx := v.u32()
	ft := at(v, "type", idx, v.m.Types)
	tab := v.tableAt(v.u32())
	if !tab.ElemType.isSubtypeOf(ValFuncref) {
		v.failf("a call through a table of %v", tab.ElemType)
	}
	if exact, ok := v.funcs[ft.key(nonNull)]; ok && exact != ft.key(0) {
		v.failf("an indirect call of type %d is not supported: the type of a function differs from it only in which references can be null", idx)
	}
	v.popType(tab.Limits.addrType())
	return ft
}

func (v *bodyValidator) instr(op byte) {
	if sig := plainSignatures[op]; sig != nil {
		v.simple(sig, false)
		return
	}
	switch op {
	case OpNop:
	case OpUnreachable:
		v.leave()
	case OpBlock, OpLoop, OpIf, OpTry:
		block := v.blockType()
		if op == OpIf {
			v.popType(ValI32)
		}
		v.popType(block.Params...)
		v.open(op, block)
	case OpTryTable:
		block := v.blockType()
		catches, err := v.r.ReadCatches()
		v.fail(err)
		for _, c := range catches {
			var got []ValType
			if !c.All {
				got = v.tagAt(c.Tag)
			}
			if c.Ref {
				got = append(slices.Clone(got), ValExnref|nonNull)
			}
			if want := v.labelTypes(c.Label); !areSubtypes(got, want) {
				v.failf("a catch clause gives %v to a label that takes %v", got, want)
			}
		}
		v.popType(block.Params...)
		v.open(op, block)
	case OpElse:
		f := v.close()
		if f.op != OpIf {
			v.failf("not in an if")
		}
		v.open(op, f.block)
	case OpCatch, OpCatchAll:
		var operands []ValType
		if op == OpCatch {
			operands = v.tagAt(v.u32())
		}
		f := v.close()
		if f.op != OpTry && f.op != OpCatch {
			v.failf("not in a try")
		}
		v.open(op, FuncType{Results: f.block.Results})
		v.push(operands...)
	case OpDelegate:
		label := v.u32()
		f := v.close()
		if f.op != OpTry {
			v.failf("not in a try")
		}
		v.frameAt(label)
		v.push(f.block.Results...)
	case OpEnd:
		f := v.close()
		if f.op == OpIf && !areSubtypes(f.block.Params, f.block.Results) {
			v.failf("an if without an else that takes %v and gives %v", f.block.Params, f.block.Results)
		}
		v.push(f.block.Results...)
	case OpBr:
		v.popType(v.labelTypes(v.u32())...)
		v.leave()
	case OpBrIf:
		types := v.labelTypes(v.u32())
		v.popType(ValI32)
		v.popType(types...)
		v.push(types...)
	case OpBrTable:
		v.brTable()
	case OpReturn:
		v.popType(v.frames[0].block.Results...)
		v.leave()
	case OpCall, OpReturnCall:
		v.call(v.funcAt(v.u32()), op == OpReturnCall)
	case OpCallIndirect, OpReturnCallIndirect:
		v.call(v.callIndirect(), op == OpReturnCallIndirect)
	case OpThrow:
		v.popType(v.tagAt(v.u32())...)
		v.leave()
	case OpRethrow:
		if f := v.frameAt(v.u32()); f.op != OpCatch && f.op != OpCatchAll {
			v.failf("the label is not of a catch")
		}
		v.leave()
	case OpThrowRef:
		v.popType(ValExnref)
		v.leave()
	case OpDrop:
		v.pop()
	case OpSelect:
		v.popType(ValI32)
		x, y := v.pop(), v.pop()
		if x.IsRef() || y.IsRef() || x != y && x != unknown && y != unknown {
			v.failf("a selection from %v and %v", y, x)
		}
		v.push(max(x, y)) // the one that is known, if one is
	case OpSelectT:
		if n := v.u32(); n != 1 {
			v.failf("a selection of %d values", n)
		}
		t := v.valType()
		v.popType(t, t, ValI32)
		v.push(t)
	case OpLocalGet:
		idx, t := v.local()
		if !t.hasDefault() && !v.isSet[idx] {
			v.failf("the local %d, which cannot be null, is not set", idx)
		}
		v.push(t)
	case OpLocalSet:
		v.setLocal()
	case OpLocalTee:
		v.push(v.setLocal())
	case OpGlobalGet:
		g := at(v, "global", v.u32(), v.m.globals)
		if g.Mutable && v.frames[0].op == OpGlobalGet {
			v.failf("the global is mutable")
		}
		v.push(g.Type)
	case OpGlobalSet:
		g := at(v, "global", v.u32(), v.m.globals)
		if !g.Mutable {
			v.failf("the global is not mutable")
		}
		v.popType(g.Type)
	case OpTableGet:
		tab := v.tableAt(v.u32())
		v.popType(tab.Limits.addrType())
		v.push(tab.ElemType)
	case OpTableSet:
		tab := v.tableAt(v.u32())
		v.popType(tab.Limits.addrType(), tab.ElemType)
	case OpMemSize:
		v.memory()
		v.push(v.mem)
	case OpMemGrow:
		v.memory()
		v.popType(v.mem)
		v.push(v.mem)
	case OpI32Const:
		_, err := v.r.ReadS32()
		v.fail(err)
		v.push(ValI32)
	case OpI64Const:
		_, err := v.r.ReadS64()
		v.fail(err)
		v.push(ValI64)
	case OpF32Const:
		_, err := v.r.ReadF32()
		v.fail(err)
		v.push(ValF32)
	case OpF64Const:
		_, err := v.r.ReadF64()
		v.fail(err)
		v.push(ValF64)
	case OpRefNull:
		t, _, err := v.m.readHeapType(v.r)
		v.fail(err)
		v.push(t)
	case OpRefIsNull:
		if t := v.pop(); !t.IsRef() && t != unknown {
			v.failf("an operand of the type %v, not a reference", t)
		}
		v.push(ValI32)
	case OpRefFunc:
		v.funcAt(v.u32())
		v.push(ValFuncref | nonNull)
	case OpPrefixFC:
		v.extended(v.u32())
	case OpPrefixFD:
		v.simd(v.u32())
	case OpPrefixFE:
		sub := v.u32()
		if sub == 0x03 { // atomic.fence
			if v.byte() != 0 {
				v.failf("a fence of an unknown kind")
			}
			return
		}
		v.prefixed(&atomicSignatures, sub, true)
	default:
		v.failf("unknown instruction")
	}
}

// brTable validates a br_table. All its labels take as many operands, of types
// that the operands on the stack have.
func (v *bodyValidator) brTable() {
	labels, err := v.r.ReadVecU32()
	v.fail(err)
	last := v.labelTypes(v.u32())
	v.popType(ValI32)
	for _, label := range labels {
		types := v.labelTypes(label)
		if v.err != nil {
			return
		}
		if len(types) != len(last) {
			v.failf("its labels take %d and %d operands", len(types), len(last))
			return
		}
		operands := make([]ValType, len(types))
		for i, want := range slices.Backward(types) {
			operands[i] = v.popOne(want)
		}
		v.push(operands...)
	}
	v.popType(last...)
	v.leave()
}

// simple validates an instruction by its signature.
func (v *bodyValidator) simple(sig *signature, atomic bool) {
	if sig.mem {
		align, offset, err := v.r.ReadMemArg()
		v.fail(err)
		v.needMemory()
		if align > sig.align || atomic && align < sig.align {
			v.failf("the alignment 1<<%d of an access to %d bytes", align, 1<<sig.align)
		}
		if v.mem == ValI32 && offset > math.MaxUint32 {
			v.failf("the offset %d", offset)
		}
	}
	if sig.lanes != 0 {
		if lane := v.byte(); lane >= sig.lanes {
			v.failf("lane %d of %d", lane, sig.lanes)
		}
	}
	v.popType(sig.params...)
	if sig.mem {
		v.popType(v.mem)
	}
	v.push(sig.results...)
}

func (v *bodyValidator) prefixed(sigs *[256]*signature, sub uint32, atomic bool) {
	if sub > 0xff || sigs[sub] == nil {
		v.failf("unknown sub-opcode 0x%02x", sub)
		return
	}
	v.simple(sigs[sub], atomic)
}

func (v *bodyValidator) simd(sub uint32) {
	switch sub {
	case 0x0c: // v128.const
		for range 16 {
			v.byte()
		}
		v.push(ValV128)
	case 0x0d: // i8x16.shuffle
		for range 16 {
			if lane := v.byte(); lane >= 32 {
				v.failf("lane %d of 32", lane)
			}
		}
		v.popType(ValV128, ValV128)
		v.push(ValV128)
	case 0x101, 0x102, 0x103, 0x104: // i32x4.relaxed_trunc_f32x4_s, …
		v.popType(ValV128)
		v.push(ValV128)
	case 0x100, 0x10d, 0x10e, 0x10f, 0x110, 0x111, 0x112: // relaxed_swizzle, _min, _max, _q15mulr_s, _dot_i8x16_i7x16_s
		v.popType(ValV128, ValV128)
		v.push(ValV128)
	case 0x105, 0x106, 0x107, 0x108, 0x109, 0x10a, 0x10b, 0x10c, 0x113: // relaxed_madd, _nmadd, _laneselect, _dot_i8x16_i7x16_add_s
		v.popType(ValV128, ValV128, ValV128)
		v.push(ValV128)
	default:
		v.prefixed(&simdSignatures, sub, false)
	}
}

// extended validates an instruction with the prefix 0xfc.
func (v *bodyValidator) extended(sub uint32) {
	data := func() {
		v.fail(has("data segment", v.u32(), len(v.m.Datas)))
		if v.m.DataCount == nil {
			v.failf("the module does not state how many data segments it has")
		}
	}
	switch sub {
	case 0, 1, 2, 3, 4, 5, 6, 7: // {i32,i64}.trunc_sat_{f32,f64}_{s,u}
		v.popType([]ValType{ValF32, ValF64}[sub>>1&1])
		v.push([]ValType{ValI32, ValI64}[sub>>2])
	case 8: // memory.init
		data()
		v.memory()
		v.popType(v.mem, ValI32, ValI32)
	case 9: // data.drop
		data()
	case 10: // memory.copy
		v.memory()
		v.memory()
		v.popType(v.mem, v.mem, v.mem)
	case 11: // memory.fill
		v.memory()
		v.popType(v.mem, ValI32, v.mem)
	case 12: // table.init
		elem := v.elemAt(v.u32())
		tab := v.tableAt(v.u32())
		if !elem.isSubtypeOf(tab.ElemType) {
			v.failf("elements of the type %v in a table of %v", elem, tab.ElemType)
		}
		v.popType(tab.Limits.addrType(), ValI32, ValI32)
	case 13: // elem.drop
		v.elemAt(v.u32())
	case 14: // table.copy
		dst, src := v.tableAt(v.u32()), v.tableAt(v.u32())
		if !src.ElemType.isSubtypeOf(dst.ElemType) {
			v.failf("a copy from a table of %v to one of %v", src.ElemType, dst.ElemType)
		}
		n := ValI32
		if dst.Limits.Is64 && src.Limits.Is64 {
			n = ValI64
		}
		v.popType(dst.Limits.addrType(), src.Limits.addrType(), n)
	case 15: // table.grow
		tab := v.tableAt(v.u32())
		v.popType(tab.ElemType, tab.Limits.addrType())
		v.push(tab.Limits.addrType())
	case 16: // table.size
		v.push(v.tableAt(v.u32()).Limits.addrType())
	case 17: // table.fill
		tab := v.tableAt(v.u32())
		v.popType(tab.Limits.addrType(), tab.ElemType, tab.Limits.addrType())
	case 19, 20: // i64.add128, i64.sub128
		v.popType(ValI64, ValI64, ValI64, ValI64)
		v.push(ValI64, ValI64)
	case 21, 22: // i64.mul_wide_s, i64.mul_wide_u
		v.popType(ValI64, ValI64)
		v.push(ValI64, ValI64)
	default:
		v.failf("unknown sub-opcode 0x%02x", sub)
	}
}
