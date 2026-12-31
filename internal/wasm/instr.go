package wasm

import (
	"encoding/binary"
	"fmt"
	"math"
)

// InstrReader is a stateful reader over a wasm function body's
// instruction stream. It is the per-instruction counterpart of the
// module-level Parser; downstream stages (SSA lowering, the
// multi-package call-graph scanner) consume the byte stream through
// the same primitives.
type InstrReader struct {
	src []byte
	pos int
}

// NewInstrReader returns a reader positioned at the start of src.
func NewInstrReader(src []byte) *InstrReader { return &InstrReader{src: src} }

// Pos returns the current byte offset.
func (r *InstrReader) Pos() int { return r.pos }

// Src returns the underlying instruction bytes. Useful for callers
// that want to extract a sub-slice (e.g. for nested-block recursion).
func (r *InstrReader) Src() []byte { return r.src }

// EOF reports whether the reader has consumed the entire stream.
func (r *InstrReader) EOF() bool { return r.pos >= len(r.src) }

// ReadByte consumes and returns one byte.
func (r *InstrReader) ReadByte() (byte, error) {
	if r.pos >= len(r.src) {
		return 0, fmt.Errorf("unexpected EOF in instruction stream")
	}
	b := r.src[r.pos]
	r.pos++
	return b, nil
}

// ReadU32 consumes an unsigned LEB128 and rejects values that don't
// fit in 32 bits.
func (r *InstrReader) ReadU32() (uint32, error) {
	v, err := r.ReadU64()
	if err != nil {
		return 0, err
	}
	if v > 0xffffffff {
		return 0, fmt.Errorf("u32 overflow")
	}
	return uint32(v), nil
}

// ReadU64 consumes an unsigned LEB128 up to 64 bits.
func (r *InstrReader) ReadU64() (uint64, error) {
	var v uint64
	var s uint
	for i := 0; i < 10; i++ {
		b, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		v |= uint64(b&0x7f) << s
		if b&0x80 == 0 {
			return v, nil
		}
		s += 7
	}
	return 0, fmt.Errorf("u64 overflow")
}

// ReadS32 consumes a signed LEB128 and rejects values that don't fit
// in 32 bits.
func (r *InstrReader) ReadS32() (int32, error) {
	v, err := r.ReadSN(32)
	if err != nil {
		return 0, err
	}
	return int32(v), nil
}

// ReadS33 consumes a signed LEB128 with up to 33 significant bits —
// used by block-type immediates.
func (r *InstrReader) ReadS33() (int64, error) {
	return r.ReadSN(33)
}

// ReadBlockType consumes a block type: -0x40 for none, the index of a function
// type, or a value type, of a typed reference only the kind.
func (r *InstrReader) ReadBlockType() (int64, error) {
	t, err := r.ReadS33()
	if err == nil && t < 0 && ValType(t&0x7f).IsTypedRef() {
		_, err = r.ReadS33() // the heap type
	}
	return t, err
}

// ReadValType consumes a value type, and returns of a typed reference only the
// kind.
func (r *InstrReader) ReadValType() (ValType, error) {
	b, err := r.ReadByte()
	if err == nil && ValType(b).IsTypedRef() {
		_, err = r.ReadS33() // the heap type
	}
	return ValType(b), err
}

// ReadS64 consumes a signed LEB128 with up to 64 significant bits.
func (r *InstrReader) ReadS64() (int64, error) {
	return r.ReadSN(64)
}

// ReadSN consumes a signed LEB128 with the given bit-width cap.
func (r *InstrReader) ReadSN(bits uint) (int64, error) {
	var v int64
	var s uint
	var b byte
	for {
		var err error
		b, err = r.ReadByte()
		if err != nil {
			return 0, err
		}
		v |= int64(b&0x7f) << s
		s += 7
		if b&0x80 == 0 {
			break
		}
		if s > bits+7 {
			return 0, fmt.Errorf("sN overflow")
		}
	}
	if s < 64 && (b&0x40) != 0 {
		v |= -1 << s
	}
	return v, nil
}

// ReadF32 consumes four little-endian bytes as a float32.
func (r *InstrReader) ReadF32() (float32, error) {
	if r.pos+4 > len(r.src) {
		return 0, fmt.Errorf("unexpected EOF reading f32")
	}
	bits := binary.LittleEndian.Uint32(r.src[r.pos:])
	r.pos += 4
	return math.Float32frombits(bits), nil
}

// ReadF64 consumes eight little-endian bytes as a float64.
func (r *InstrReader) ReadF64() (float64, error) {
	if r.pos+8 > len(r.src) {
		return 0, fmt.Errorf("unexpected EOF reading f64")
	}
	bits := binary.LittleEndian.Uint64(r.src[r.pos:])
	r.pos += 8
	return math.Float64frombits(bits), nil
}

// ReadMemArg reads (align: u32, offset: u64). Both are unsigned
// LEB128; the offset is 64-bit so memory64 memargs decode losslessly.
// That one of a 32-bit memory has no more than 32 bits is for the caller
// to verify. The index of the memory, which may stand between them, can only
// be that of the one memory a module has.
func (r *InstrReader) ReadMemArg() (align uint32, offset uint64, err error) {
	align, err = r.ReadU32()
	if err != nil {
		return
	}
	const hasIndex = 0x40
	if align&hasIndex != 0 {
		align &^= hasIndex
		var idx uint32
		if idx, err = r.ReadU32(); err == nil && idx != 0 {
			err = fmt.Errorf("access to memory %d", idx)
		}
		if err != nil {
			return
		}
	}
	offset, err = r.ReadU64()
	return
}

// ReadVecU32 reads a vec(u32).
func (r *InstrReader) ReadVecU32() ([]uint32, error) {
	n, err := r.ReadU32()
	if err != nil {
		return nil, err
	}
	if int64(n) > int64(len(r.src)-r.pos) { // each has a byte at least
		return nil, fmt.Errorf("unexpected EOF in a vector of %d", n)
	}
	out := make([]uint32, n)
	for i := range out {
		v, err := r.ReadU32()
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

// Catch is a clause of a try_table: where an exception that its body raises
// goes.
type Catch struct {
	All   bool   // any exception, not only one of Tag
	Ref   bool   // the branch carries a reference to the exception, too
	Tag   uint32 // whose operands the branch carries
	Label uint32 // seen from outside the try_table
}

// ReadCatches reads the clauses of a try_table, which follow its block type.
func (r *InstrReader) ReadCatches() ([]Catch, error) {
	n, err := r.ReadU32()
	if err != nil {
		return nil, err
	}
	var out []Catch
	for range n {
		kind, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		if kind > 3 {
			return nil, fmt.Errorf("catch clause of kind 0x%02x", kind)
		}
		c := Catch{All: kind&2 != 0, Ref: kind&1 != 0}
		if !c.All {
			if c.Tag, err = r.ReadU32(); err != nil {
				return nil, err
			}
		}
		if c.Label, err = r.ReadU32(); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// SkipImmediates advances r past the immediate operands of opcode op
// without doing any semantic decoding. Mirrors the instruction shapes
// the SSA lowering pass handles; opcodes whose immediate shape isn't
// modeled here return an error so callers stay in sync with the
// instruction set wasm2go actually emits. Silent fall-through used to
// drop real call edges (e.g. when an unknown opcode was followed by a
// `call` opcode value that SkipImmediates then misread as raw bytes).
func (r *InstrReader) SkipImmediates(op byte) error {
	// 0xfe-prefixed threads-proposal atomics.
	if op == OpPrefixFE {
		sub, err := r.ReadU32()
		if err != nil {
			return err
		}
		if sub == 0x03 { // atomic.fence: one reserved 0x00 byte
			_, err := r.ReadByte()
			return err
		}
		if sub <= 0x4e { // wait/notify/loads/stores/RMWs: memarg
			_, _, err := r.ReadMemArg()
			return err
		}
		return fmt.Errorf("unknown 0xfe sub-opcode 0x%02x", sub)
	}
	// 0xfd-prefixed SIMD ops. Immediate shapes by sub-opcode range:
	// loads/stores take a memarg, v128.const and i8x16.shuffle take 16 raw
	// bytes, extract/replace_lane take one lane byte, the load/store_lane
	// family takes memarg + lane byte; every other op has no immediates.
	if op == OpPrefixFD {
		sub, err := r.ReadU32()
		if err != nil {
			return err
		}
		switch {
		case sub <= 0x0b: // v128.load*, v128.store
			_, _, err := r.ReadMemArg()
			return err
		case sub == 0x0c || sub == 0x0d: // v128.const, i8x16.shuffle
			for i := 0; i < 16; i++ {
				if _, err := r.ReadByte(); err != nil {
					return err
				}
			}
			return nil
		case sub >= 0x15 && sub <= 0x22: // extract_lane / replace_lane
			_, err := r.ReadByte()
			return err
		case sub >= 0x54 && sub <= 0x5b: // v128.load/store N_lane
			if _, _, err := r.ReadMemArg(); err != nil {
				return err
			}
			_, err := r.ReadByte()
			return err
		case sub == 0x5c || sub == 0x5d: // v128.load32_zero / load64_zero
			_, _, err := r.ReadMemArg()
			return err
		case sub <= 0xff: // plain lane / arithmetic ops
			return nil
		}
		return fmt.Errorf("unknown 0xfd sub-opcode 0x%02x", sub)
	}
	// 0xfc-prefixed extended ops.
	if op == OpPrefixFC {
		sub, err := r.ReadU32()
		if err != nil {
			return err
		}
		switch sub {
		case 0, 1, 2, 3, 4, 5, 6, 7:
			// saturating-trunc family: no immediates.
			return nil
		case 8: // memory.init: dataIdx + memIdx
			if _, err := r.ReadU32(); err != nil {
				return err
			}
			if _, err := r.ReadU32(); err != nil {
				return err
			}
			return nil
		case 9: // data.drop: dataIdx
			if _, err := r.ReadU32(); err != nil {
				return err
			}
			return nil
		case 10: // memory.copy: dst memIdx + src memIdx
			if _, err := r.ReadU32(); err != nil {
				return err
			}
			if _, err := r.ReadU32(); err != nil {
				return err
			}
			return nil
		case 11: // memory.fill: memIdx
			if _, err := r.ReadU32(); err != nil {
				return err
			}
			return nil
		case 12: // table.init: elemIdx + tableIdx
			if _, err := r.ReadU32(); err != nil {
				return err
			}
			if _, err := r.ReadU32(); err != nil {
				return err
			}
			return nil
		case 13: // elem.drop: elemIdx
			if _, err := r.ReadU32(); err != nil {
				return err
			}
			return nil
		case 14: // table.copy: dst tableIdx + src tableIdx
			if _, err := r.ReadU32(); err != nil {
				return err
			}
			if _, err := r.ReadU32(); err != nil {
				return err
			}
			return nil
		case 15, 16, 17: // table.grow / table.size / table.fill: tableIdx
			if _, err := r.ReadU32(); err != nil {
				return err
			}
			return nil
		case 19, 20, 21, 22: // i64.add128 / i64.sub128 / i64.mul_wide_s / i64.mul_wide_u
			return nil
		}
		return fmt.Errorf("unsupported 0xFC subop %d", sub)
	}
	switch op {
	case OpBr, OpBrIf, OpLocalGet, OpLocalSet, OpLocalTee,
		OpGlobalGet, OpGlobalSet, OpTableGet, OpTableSet, OpCall, OpReturnCall,
		// EH: catch/throw take a tag index; rethrow/delegate a label index.
		OpCatch, OpThrow, OpRethrow, OpDelegate:
		if _, err := r.ReadU32(); err != nil {
			return err
		}
		return nil
	case OpRefFunc:
		// ref.func names a function whose address is taken; the call-
		// graph caller (scanDirectCalls) must read the index itself so
		// it can extend the live-function set with the target. Here we
		// only need to advance past the immediate.
		if _, err := r.ReadU32(); err != nil {
			return err
		}
		return nil
	case OpRefNull:
		// The heap type, which can be the index of a type.
		if _, err := r.ReadS33(); err != nil {
			return err
		}
		return nil
	case OpCallIndirect, OpReturnCallIndirect:
		// type idx + table idx
		if _, err := r.ReadU32(); err != nil {
			return err
		}
		if _, err := r.ReadU32(); err != nil {
			return err
		}
		return nil
	case OpBrTable:
		labels, err := r.ReadVecU32()
		if err != nil {
			return err
		}
		_ = labels
		if _, err := r.ReadU32(); err != nil { // default
			return err
		}
		return nil
	case OpBlock, OpLoop, OpIf, OpTry:
		// blocktype (try opens a handler region with a blocktype)
		if _, err := r.ReadBlockType(); err != nil {
			return err
		}
		return nil
	case OpTryTable:
		if _, err := r.ReadBlockType(); err != nil {
			return err
		}
		_, err := r.ReadCatches()
		return err
	case OpElse, OpEnd, OpReturn, OpUnreachable, OpNop, OpDrop, OpSelect, OpCatchAll, OpThrowRef, OpRefIsNull:
		return nil
	case OpSelectT:
		// vec(valtype)
		n, err := r.ReadU32()
		if err != nil {
			return err
		}
		for i := uint32(0); i < n; i++ {
			if _, err := r.ReadValType(); err != nil {
				return err
			}
		}
		return nil
	case OpMemSize, OpMemGrow:
		if _, err := r.ReadU32(); err != nil {
			return err
		}
		return nil
	case OpI32Const:
		if _, err := r.ReadS32(); err != nil {
			return err
		}
		return nil
	case OpI64Const:
		if _, err := r.ReadS64(); err != nil {
			return err
		}
		return nil
	case OpF32Const:
		if _, err := r.ReadF32(); err != nil {
			return err
		}
		return nil
	case OpF64Const:
		if _, err := r.ReadF64(); err != nil {
			return err
		}
		return nil
	}
	// Loads and stores.
	if op >= 0x28 && op <= 0x3e {
		_, _, err := r.ReadMemArg()
		return err
	}
	// Numeric ops have no immediates (they all read from the stack).
	if op >= 0x45 && op <= 0xC4 {
		return nil
	}
	return fmt.Errorf("unknown opcode 0x%02x", op)
}
