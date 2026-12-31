package codegen

import (
	"fmt"
	"go/ast"
	"go/token"
	"math/bits"
	"strconv"

	"github.com/goccy/wasm2go/internal/ssa"
)

// emit_memops.go renders wasm linear-memory load/store ops as an
// inline `unsafe.Pointer` expression instead of a per-access helper
// CALL.
//
// Background: the Go wasm linker rejects any function whose internal
// PC counter reaches 65536 with "function too big: %s exceeds 65536
// blocks" (cmd/internal/obj/wasm/wasmobj.go). On the wasm backend
// each emitted CALL increments PC, so a function with N memory
// accesses pays at least N PC if every access goes through a helper
// call. Helpers cannot be relied on to be inlined either: Go's mid-
// stack inliner declines to inline them inside very large callers
// (caller-size budget), so once a transpiled function gets big enough
// the helper-call form alone is enough to blow the PC cap.
//
// The inline form collapses an access to a single expression:
//
//	*(*T)(unsafe.Add(unsafe.Add(unsafe.Pointer(unsafe.SliceData(m.Memory)), uint32(base)), offset))
//
// Every step is a Go compiler intrinsic — no CALL, no PC++. The
// shared slice header (m.Memory) is read fresh on every access so
// memory.grow reallocations between calls are picked up without any
// stale-pointer hazard.
//
// Bounds check
//
// The wasm spec traps on out-of-bounds memory access. A wasm32 access
// itself carries no bounds check; the memory layout enforces it instead.
// On 64-bit linux, darwin and windows a wasm32 linear memory sits at the
// start of a reservation that covers every address an access can form (base
// + u32 address + u32 offset, plus the access width), and only the instance's
// own pages are mapped readable and writable — see
// helpers/linearmem_guard.go. An out-of-range access faults in the
// reservation, and the export entry points turn that fault into the
// out-of-bounds trap. Access cost stays zero. Other hosts have no such
// bound and are not covered. A memory64 address has no bound a
// reservation could cover, so memory64 accesses are checked explicitly,
// except where an earlier check implies it (see "Memory64 bounds checks"
// in emit_memguard.go).
//
// Entry points
//
// emitMemLoadExpr returns an ast.Expr suitable for both inline use
// and as the RHS of a hoisted `vN = ...` assignment (emit.ComputeHoist
// already force-hoists every OpLoad*, so loads always come out as
// assignments at their definition site).
//
// emitMemStoreStmt returns a single ast.Stmt — the RHS cast for
// narrowing stores (i32.store8 / i32.store16 / i64.store32 / ...)
// relies on emit.ComputeHoist having force-hoisted args[1] so the cast
// is a runtime conversion and Go's constant evaluator never sees
// the out-of-range literal.

// emitMemLoadExpr renders the read expression for an OpLoad* value.
//
//	full-width:        *(*T)(unsafe.Add(unsafe.Add(..., uint32(base)), offset))
//	with outer cast:   <outerCast>(*(*T)(unsafe.Add(...)))
//
// The outer cast handles wasm's sub-word sign- or zero-extension
// (i32.load8_u reads `uint8` and widens to `int32`, etc.).
func (em *ssaEmitter) emitMemLoadExpr(v *ssa.Value, emitExpr func(*ssa.Value) (ast.Expr, error)) (ast.Expr, error) {
	spec, ok := loadSpec(v)
	if !ok {
		return nil, fmt.Errorf("emitMemLoadExpr: not a load op: %v", v.Op)
	}
	baseExpr, err := emitExpr(v.Args[0])
	if err != nil {
		return nil, err
	}
	// Non-atomic loads are ordinary typed-pointer dereferences on every
	// module, shared or not. wasm gives non-atomic accesses hardware-like
	// coherence and the CPU keeps another agent's stores visible; only the
	// explicit atomic ops (lowered to OpAtomicCall helpers) need ordering.
	expr := em.unsafeDerefExpr(spec, baseExpr, uint64(v.AuxInt), v.Args[0])
	if spec.outerCast != "" {
		expr = &ast.CallExpr{Fun: newID(spec.outerCast), Args: []ast.Expr{expr}}
	}
	return expr, nil
}

// emitMemStoreStmt renders an OpStore* as one assignment statement:
//
//	*(*T)(unsafe.Add(...)) = val               // no cast (i32.store, i64.store, fN.store)
//	*(*T)(unsafe.Add(...)) = T(val)            // narrowing (i32.store8, i32.store16,
//	                                           //            i64.store32, i64.store16, i64.store8)
//
// Narrowing stores pick UNSIGNED elemTypes (uint8 / uint16 / uint32)
// to match the wasm spec's "store the low N bits" semantics, and
// rely on emit.ComputeHoist having force-hoisted args[1] so the cast
// operand is always a typed local variable. The constant-evaluator
// quirk `uint8(int32(255))` produces "constant 255 overflows int8" /
// "constant -1 overflows uint8" depending on choice of signedness;
// using a typed-variable operand sidesteps the check entirely.
func (em *ssaEmitter) emitMemStoreStmt(v *ssa.Value, emitExpr func(*ssa.Value) (ast.Expr, error)) (ast.Stmt, error) {
	spec, ok := storeSpec(v)
	if !ok {
		return nil, fmt.Errorf("emitMemStoreStmt: not a store op: %v", v.Op)
	}
	baseExpr, err := emitExpr(v.Args[0])
	if err != nil {
		return nil, err
	}
	valExpr, err := emitExpr(v.Args[1])
	if err != nil {
		return nil, err
	}
	dst := em.unsafeDerefExpr(spec, baseExpr, uint64(v.AuxInt), v.Args[0])
	// A full-width store writes a cell of the value's own type.
	rhs := em.untypedInt(v.Args[1], valExpr)
	if spec.elemType.name != spec.valSrcType {
		rhs = &ast.CallExpr{Fun: newID(spec.elemType.name), Args: []ast.Expr{valExpr}}
	}
	return &ast.AssignStmt{
		Tok: token.ASSIGN,
		Lhs: []ast.Expr{dst},
		Rhs: []ast.Expr{rhs},
	}, nil
}

// unsafeDerefExpr builds the typed-pointer dereference used as both
// the load source and the store destination:
//
//	*(*<elemType>)(<memPtrExpr>)
//
// m.M is the per-Module unsafe.Pointer cache populated by New() and
// kept current by memoryGrow's reallocate path. Reslice grows leave
// the underlying data pointer unchanged, so the cache stays valid
// across every memory.grow that fits in the existing capacity; only
// the rare reallocating grow refreshes m.M, and it does so atomically
// before returning to the caller. The result is one shared pointer
// every load/store can deref without any per-function prologue or
// per-call refresh statements.
func (em *ssaEmitter) unsafeDerefExpr(spec memOpSpec, baseExpr ast.Expr, offset uint64, baseVal *ssa.Value) ast.Expr {
	return derefExpr(spec.elemType.name, em.memPtrExpr(baseExpr, offset, baseVal))
}

// derefExpr returns *(*typ)(ptr).
func derefExpr(typ string, ptr ast.Expr) ast.Expr {
	castFn := &ast.ParenExpr{X: &ast.StarExpr{X: newID(typ)}}
	return &ast.StarExpr{X: &ast.CallExpr{Fun: castFn, Args: []ast.Expr{ptr}}}
}

// memPtrExpr returns the pointer to the byte at baseExpr plus the static
// offset of an access:
//
//	unsafe.Add(m.M, <addr>)
//	unsafe.Add(unsafe.Add(m.M, <addr>), <off>)
//
// The arguments are passed to unsafe.Add directly — Add's signature
// is `Add(ptr Pointer, len IntegerType) Pointer` and the spec already
// performs the implicit uintptr conversion, so the caller does not need
// to wrap it. wasm i32 addresses are semantically unsigned 32-bit, so
// for runtime int32 SSA values we wrap in uint32(...) to prevent Go's
// sign-extension to uintptr on 64-bit hosts; positive untyped constants
// are passed bare.
//
// Registers "unsafe" with the translator so the generated file picks
// up the import.
func (em *ssaEmitter) memPtrExpr(baseExpr ast.Expr, offset uint64, baseVal *ssa.Value) ast.Expr {
	em.useImport("unsafe")
	ptr := em.memBasePtrExpr()
	addr, off := em.memOffsetExpr(baseExpr, offset, baseVal)
	for _, n := range []ast.Expr{addr, off} {
		if n != nil {
			ptr = unsafeAdd(ptr, n)
		}
	}
	return ptr
}

// unsafeAdd returns unsafe.Add(ptr, n).
func unsafeAdd(ptr, n ast.Expr) ast.Expr {
	return &ast.CallExpr{Fun: &ast.SelectorExpr{X: newID("unsafe"), Sel: newID("Add")}, Args: []ast.Expr{ptr, n}}
}

// memBasePtrExpr returns the expression for the linear-memory base
// pointer at a load/store site. When the function hoisted the base
// (see emitFuncBody) this is the `mBase` LOCAL — which the Go
// compiler can keep in a register across unsafe stores, unlike the
// `m.M` FIELD it shadows, because a local whose address never
// escapes cannot be aliased by a store. Functions without memops
// (never reached here) and non-hoisted contexts fall back to the
// field read. See emitModuleStruct (where the M field is declared)
// and memoryGrow (where M is refreshed on reallocate) for the
// lifecycle.
func (em *ssaEmitter) memBasePtrExpr() ast.Expr {
	if em.memBaseHoisted {
		return newID(memBaseLocal)
	}
	return &ast.SelectorExpr{X: newID("m"), Sel: newID("M")}
}

// memOffsetExpr returns the integers passed to unsafe.Add: the address, and
// the static offset where it is added on its own (else nil). The two are not
// added as uint32: their sum may pass 2^32, which is out of bounds, and gc
// computes an address with several offsets once this way. It
// elides redundant casts and routes large constant offsets through
// the package-level _consts table:
//
//   - A constant baseExpr emitted as int32(N) by emitConst is unwrapped:
//     small totals (< constAddrThreshold) become a bare untyped literal
//     `N+offset`; large totals are stored once in the file's _consts
//     table and emitted as `_consts[<idx>]`.
//   - Values whose int32 representation has the high bit set keep the
//     uint32 wrap so the bit pattern survives Go's sign-extension to
//     uintptr (only applies on the inline literal path; table entries
//     already hold the full uintptr bit pattern).
//   - Runtime int32 baseExprs are wrapped in uint32(...) for the same
//     zero-extension guarantee.
func (em *ssaEmitter) memOffsetExpr(baseExpr ast.Expr, offset uint64, baseVal *ssa.Value) (addr, off ast.Expr) {
	if em.mem64 {
		return em.memOffsetExpr64(baseExpr, offset, baseVal), nil
	}
	n, ok := constInt32(baseExpr)
	if !ok {
		// The AST shape check misses a constant base that was HOISTED
		// into a local (usage ≥ 2 — e.g. an inlined callee whose
		// address parameter was a constant at the call site): baseExpr
		// is then just `vN`, but gc's own constant propagation sees
		// through the local and re-materialises the total as a huge
		// addressing-mode immediate, reproducing the exact literal-pool
		// failure the _consts table exists to prevent ("LDPSW ...:
		// constant is not in pool" on arm64). Detect constness on the
		// SSA value instead of the AST shape.
		if c := ssaConstBase(baseVal); c != nil {
			n = int32(c.AuxInt)
			ok = true
		}
	}
	if !ok {
		// baseExpr is not a compile-time int32 constant — fall back to
		// the runtime cast path with an explicit uint32 wrap so wasm's
		// unsigned-i32 address semantics survive Go's sign-extension
		// to uintptr.
		addr = &ast.CallExpr{Fun: newID("uint32"), Args: []ast.Expr{baseExpr}}
		if offset != 0 {
			off = uintLit(offset)
			// A large static offset added to a runtime index must NOT be
			// emitted as a bare immediate: the gc ARM64 backend fuses
			// adjacent f64 loads at a common base into an FLDPD (load-pair)
			// and bakes the offset into its immediate field, whose range
			// is tiny — a multi-MB offset then fails to assemble
			// ("constant is not in pool"). Routing the offset through the
			// _consts table forces a runtime memory load, so the backend
			// keeps the offset in a register (register-offset LDR) and no
			// out-of-range immediate is ever formed.
			if offset >= largeConstThreshold && em.t != nil {
				off = em.constsIndexExpr(offset)
			}
		}
		return addr, off
	}
	total := uint64(uint32(n)) + offset
	// Large positive offsets land in the table. Negative-int32
	// constants (high-bit-set unsigned addresses) ALWAYS go to the
	// table — they're always above the threshold once interpreted
	// as uint64, and the table entry stores the full pattern so we
	// don't need the uint32 wrap on the access site.
	if total >= constAddrThreshold && em.t != nil {
		return em.constsIndexExpr(total), nil
	}
	if n >= 0 {
		return uintLit(total), nil
	}
	return &ast.CallExpr{Fun: newID("uint32"), Args: []ast.Expr{uintLit(total)}}, nil
}

// memOffsetExpr64 is memOffsetExpr for a memory64 module: the address
// is a u64 and effective-address arithmetic is u64 (mod 2^64), so no
// 32-bit wrap is ever applied. Large constant totals still route
// through the _consts table for the same addressing-immediate reasons.
func (em *ssaEmitter) memOffsetExpr64(baseExpr ast.Expr, offset uint64, baseVal *ssa.Value) ast.Expr {
	if c := ssaConstBase64(baseVal); c != nil {
		total := uint64(c.AuxInt) + offset
		if total >= constAddrThreshold && em.t != nil {
			return em.constsIndexExpr(total)
		}
		return uintLit(total)
	}
	addr := ast.Expr(&ast.CallExpr{Fun: newID("uint64"), Args: []ast.Expr{baseExpr}})
	if offset != 0 {
		var off ast.Expr = uintLit(offset)
		if offset >= largeConstThreshold && em.t != nil {
			off = &ast.CallExpr{Fun: newID("uint64"), Args: []ast.Expr{em.constsIndexExpr(offset)}}
		}
		addr = &ast.BinaryExpr{X: addr, Op: token.ADD, Y: off}
	}
	return addr
}

// ssaConstBase64 is ssaConstBase for i64 addresses.
func ssaConstBase64(v *ssa.Value) *ssa.Value {
	for v != nil && v.Op == ssa.OpCopy && len(v.Args) == 1 {
		v = v.Args[0]
	}
	if v != nil && v.Op == ssa.OpConst64 {
		return v
	}
	return nil
}

// ssaConstBase peels OpCopy chains and returns the OpConst32 value a
// memory-access base resolves to, or nil when the base is not a
// compile-time constant at the SSA level.
func ssaConstBase(v *ssa.Value) *ssa.Value {
	for v != nil && v.Op == ssa.OpCopy && len(v.Args) == 1 {
		v = v.Args[0]
	}
	if v != nil && v.Op == ssa.OpConst32 {
		return v
	}
	return nil
}

// constsIndexExpr returns `_consts[<idx>]` for the given constant
// value, registering it in the current file's table on first use.
func (em *ssaEmitter) constsIndexExpr(value uint64) ast.Expr { return em.t.constsIndexExpr(value) }

func (t *translator) constsIndexExpr(value uint64) ast.Expr {
	idx := t.useLargeConst(value)
	return &ast.IndexExpr{
		X:     newID("_consts"),
		Index: &ast.BasicLit{Kind: token.INT, Value: strconv.Itoa(idx)},
	}
}

// constInt32 reports whether expr is a compile-time int32 constant
// in the form produced by goConstI32, i.e. `int32(N)` where N is a
// non-negative integer literal, and returns its value when it is.
//
// The (value, ok) shape is deliberate: "expression matches this
// pattern" is a binary classification, not a fallible operation, so
// the (value, ok) idiom (cf. `v, ok := m[k]`) is the right fit.
// Callers must inspect `ok` and route the !ok case explicitly.
//
// goConstI32 is the SSA emitter's only source of i32 constants used
// as memory addresses, so this is the only form the caller needs to
// recognise: every other expression returns (0, false) and the caller
// emits the runtime cast path.
//
// Negative-i32 constants are emitted as `int32(-N)` — an inner
// UnaryExpr around the BasicLit — and intentionally do not match
// here; they need the uint32 sign-extension wrap and so are handled
// by the runtime path.
//
// The `int32(N)` cast itself asserts at the Go-source level that N
// fits int32: Go's compiler rejects any other literal, which takes the
// runtime path here, too.
func constInt32(expr ast.Expr) (int32, bool) {
	call, isCall := expr.(*ast.CallExpr)
	if !isCall {
		return 0, false
	}
	id, isIdent := call.Fun.(*ast.Ident)
	if !isIdent || id.Name != "int32" || len(call.Args) != 1 {
		return 0, false
	}
	lit, isLit := call.Args[0].(*ast.BasicLit)
	if !isLit || lit.Kind != token.INT {
		return 0, false
	}
	n, err := strconv.ParseInt(lit.Value, 0, 32)
	if err != nil {
		return 0, false
	}
	return int32(n), true
}

// memElem is the Go type as which an access reads or writes the memory.
type memElem struct {
	name string
	size uint64 // in bytes
}

var (
	elemInt8    = memElem{"int8", 1}
	elemUint8   = memElem{"uint8", 1}
	elemInt16   = memElem{"int16", 2}
	elemUint16  = memElem{"uint16", 2}
	elemInt32   = memElem{"int32", 4}
	elemUint32  = memElem{"uint32", 4}
	elemInt64   = memElem{"int64", 8}
	elemUint64  = memElem{"uint64", 8}
	elemFloat32 = memElem{"float32", 4}
	elemFloat64 = memElem{"float64", 8}
)

// memOpSpec describes one memory op's in-memory shape.
//
//   - elemType:   Go type used as the deref target.
//   - outerCast:  optional cast wrapping the load result (sub-word
//     sign/zero extension); empty when elemType already
//     matches the SSA result type.
//   - valSrcType: only used for stores — the Go type of the SSA value
//     being stored. When valSrcType != elemType the
//     emitter wraps `vN` in `elemType(vN)`.
type memOpSpec struct {
	elemType   memElem
	outerCast  string
	valSrcType string
}

// loadSpec returns the access spec for an OpLoad* value.
func loadSpec(v *ssa.Value) (memOpSpec, bool) {
	intCast := "int32"
	if v.Type == ssa.TypeI64 {
		intCast = "int64"
	}
	switch v.Op {
	case ssa.OpLoad8U:
		return memOpSpec{elemType: elemUint8, outerCast: intCast}, true
	case ssa.OpLoad8S:
		return memOpSpec{elemType: elemInt8, outerCast: intCast}, true
	case ssa.OpLoad16U:
		return memOpSpec{elemType: elemUint16, outerCast: intCast}, true
	case ssa.OpLoad16S:
		return memOpSpec{elemType: elemInt16, outerCast: intCast}, true
	case ssa.OpLoad32:
		// i32.load: full-width 32-bit load, no extension.
		return memOpSpec{elemType: elemInt32}, true
	case ssa.OpLoad32U:
		// i64.load32_u: read uint32, zero-extend to int64.
		return memOpSpec{elemType: elemUint32, outerCast: "int64"}, true
	case ssa.OpLoad32S:
		// i64.load32_s: read int32, sign-extend to int64.
		return memOpSpec{elemType: elemInt32, outerCast: "int64"}, true
	case ssa.OpLoad64:
		return memOpSpec{elemType: elemInt64}, true
	case ssa.OpLoadF32:
		return memOpSpec{elemType: elemFloat32}, true
	case ssa.OpLoadF64:
		return memOpSpec{elemType: elemFloat64}, true
	}
	return memOpSpec{}, false
}

// storeSpec returns the access spec for an OpStore* value.
//
// Sub-word stores use UNSIGNED elemTypes (uint8 / uint16 / uint32) to
// match the wasm spec ("store the low N bits as the unsigned
// representation"); a signed elemType would semantically misrepresent
// the operation (i32.store8 of 255 must write 0xFF, not "out of int8
// range"). The cast in emitMemStoreStmt is a runtime conversion
// because args[1] is force-hoisted by emit.ComputeHoist.
//
// For non-narrowing stores (i32.store, i64.store, fN.store) elemType
// equals valSrcType and no cast is emitted.
func storeSpec(v *ssa.Value) (memOpSpec, bool) {
	if len(v.Args) < 2 || v.Args[1] == nil {
		return memOpSpec{}, false
	}
	valSrc := "int32"
	if v.Args[1].Type == ssa.TypeI64 {
		valSrc = "int64"
	}
	switch v.Op {
	case ssa.OpStore8:
		return memOpSpec{elemType: elemUint8, valSrcType: valSrc}, true
	case ssa.OpStore16:
		return memOpSpec{elemType: elemUint16, valSrcType: valSrc}, true
	case ssa.OpStore32:
		// i32.store: identity. i64.store32: low 32 bits as unsigned.
		if valSrc == "int64" {
			return memOpSpec{elemType: elemUint32, valSrcType: "int64"}, true
		}
		return memOpSpec{elemType: elemInt32, valSrcType: "int32"}, true
	case ssa.OpStore64:
		return memOpSpec{elemType: elemInt64, valSrcType: "int64"}, true
	case ssa.OpStoreF32:
		return memOpSpec{elemType: elemFloat32, valSrcType: "float32"}, true
	case ssa.OpStoreF64:
		return memOpSpec{elemType: elemFloat64, valSrcType: "float64"}, true
	}
	return memOpSpec{}, false
}

// Inline atomics
//
// The four full-width aligned atomic accesses (i32/i64 atomic
// load/store) are emitted inline as sync/atomic intrinsics instead of
// the base.AtomicLoad*/AtomicStore* helper calls:
//
//	int32(atomic.LoadUint32((*uint32)(unsafe.Add(mBase, <off>))))
//	atomic.StoreUint32((*uint32)(unsafe.Add(mBase, <off>)), uint32(vN))
//
// The helper chain is three //go:noinline calls deep (AtomicLoad32 →
// AtomicPtr32 → AtomicEA — noinline so the closure-taking RMW helpers
// stay representable in the gcasm bundler, see helpers.go), which is
// what a wasm engine emits as ONE machine instruction. Interpreter-style
// guests hit an atomic load on every dispatch (interrupt-flag checks),
// so the call chain shows up as tens of percent of runtime.
// sync/atomic Load/Store are Go compiler intrinsics — a plain MOV /
// LDAR / STLR-class instruction, no CALL — and give exactly the
// seq-cst ordering the wasm threads proposal requires.
//
// Bounds are enforced as for plain loads and stores (see the top of
// this file). A statement before the access traps where its address is not
// aligned (atomicAlignmentGuard).
//
// Read-modify-write atomics (every family: add, sub, and, or, xor, xchg,
// cmpxchg, at every width) are emitted as a call of a small helper that
// takes the pointer computed here (helpers.go, "Read-modify-write atomics on
// a pointer"):
//
//	int32(atomicRmwAddU32((*uint32)(unsafe.Add(mBase, <off>)), ui32(vN)))
//	int32(atomicRmwAddLane(unsafe.Add(mBase, <off>), 0xffff, ui32(vN)))
//
// The helpers take no Module and no closure, so the Go compiler inlines
// them: a full-width add becomes one LOCK XADD / LDADDAL. Lanes of 8 and 16
// bits go through the ...Lane helpers, which work on the 32-bit word
// holding the lane; the rmw32 forms of i64 are the 32-bit helpers with the
// result zero-extended. Bounds and alignment are handled as for the inline
// loads and stores above, which means one difference from the helpers
// these replace: on a shared memory, whose pages are committed up to its
// declared maximum, an access past memory.size but within that maximum does
// not trap (the helpers compared every access with memory.size).
//
// Sub-word loads and stores, wait/notify and fence keep the helper form;
// they are far off any hot path.

// atomicInlineSpec describes one atomic op emitted inline: the width it
// accesses and how it is rendered. A load or store names the sync/atomic
// function (fn) and a read-modify-write the helper it calls (rmw).
type atomicInlineSpec struct {
	elemType memElem
	fn       string // sync/atomic function name of a load or store
	loadCast string // int32 / int64 wrap on load and read-modify-write results; "" for stores
	isStore  bool

	rmw     string // the read-modify-write helper; "" for a load or store
	operand string // uint32 / uint64: the helper's operand type
	cmpxchg bool   // two operands, expected and replacement
}

// atomicInlineSpecs maps OpAtomicCall helper names (lower.go feAtomics)
// to their inline form, in both address widths, since the op itself is
// identical and only the effective-address arithmetic differs (see
// memOffsetExpr / memOffsetExpr64); absence means "keep the helper
// call".
var atomicInlineSpecs = map[string]atomicInlineSpec{
	"atomicLoad32":      {elemType: elemUint32, fn: "LoadUint32", loadCast: "int32"},
	"atomicLoad64":      {elemType: elemUint64, fn: "LoadUint64", loadCast: "int64"},
	"atomicStore32":     {elemType: elemUint32, fn: "StoreUint32", isStore: true},
	"atomicStore64":     {elemType: elemUint64, fn: "StoreUint64", isStore: true},
	"atomicLoad32_m64":  {elemType: elemUint32, fn: "LoadUint32", loadCast: "int32"},
	"atomicLoad64_m64":  {elemType: elemUint64, fn: "LoadUint64", loadCast: "int64"},
	"atomicStore32_m64": {elemType: elemUint32, fn: "StoreUint32", isStore: true},
	"atomicStore64_m64": {elemType: elemUint64, fn: "StoreUint64", isStore: true},
}

func init() {
	// The read-modify-write families, named as lower.go names them.
	families := []string{"Add", "Sub", "And", "Or", "Xor", "Xchg", "Cmpxchg"}
	sizes := []struct {
		suffix   string
		elemType memElem
		result   string // the wasm result type
	}{
		{"32", elemUint32, "int32"}, {"64", elemUint64, "int64"},
		{"32_8u", elemUint8, "int32"}, {"32_16u", elemUint16, "int32"},
		{"64_8u", elemUint8, "int64"}, {"64_16u", elemUint16, "int64"}, {"64_32u", elemUint32, "int64"},
	}
	for _, f := range families {
		for _, sz := range sizes {
			spec := atomicInlineSpec{
				elemType: sz.elemType,
				loadCast: sz.result,
				operand:  "uint32",
				cmpxchg:  f == "Cmpxchg",
			}
			switch sz.elemType {
			case elemUint8, elemUint16:
				spec.rmw = "atomicRmw" + f + "Lane"
			case elemUint32:
				spec.rmw = "atomicRmw" + f + "U32"
			case elemUint64:
				spec.rmw = "atomicRmw" + f + "U64"
				spec.operand = "uint64"
			}
			name := "atomicRmw" + f + sz.suffix
			atomicInlineSpecs[name] = spec
			atomicInlineSpecs[name+"_m64"] = spec
		}
	}
}

// atomicInlineAccess reports whether the OpAtomicCall v is emitted inline
// (see emitAtomicInline) and returns its spec and static offset. The offset
// is the OpConst32 (wasm32) or OpConst64 (memory64) the lowering built; its
// width decides the truncation-free extraction. memOffsetExpr dispatches on
// em.mem64 for the address math.
func (em *ssaEmitter) atomicInlineAccess(v *ssa.Value) (atomicInlineSpec, uint64, bool) {
	name, _ := v.Aux.(string)
	spec, ok := atomicInlineSpecs[name]
	if !ok {
		return atomicInlineSpec{}, 0, false
	}
	if em.mem64 {
		off := ssaConstBase64(v.Args[1])
		if off == nil {
			return atomicInlineSpec{}, 0, false
		}
		return spec, uint64(off.AuxInt), true
	}
	off := ssaConstBase(v.Args[1])
	if off == nil {
		return atomicInlineSpec{}, 0, false
	}
	return spec, uint64(uint32(off.AuxInt)), true
}

// memExactBound is the bound of a memory64 load, store or inline atomic v
// where memory is no reservation, and nil for any other value: the
// condition under which its bytes leave memory.size,
//
//	uint64(base)|(m.memSize.Load()-uint64(base+end)) >= 1<<48
//
// end is the access's static offset plus its width, and base+end the
// guest's i64 sum, which wraps as the u64 one does. memory.size is at most
// 2^48 (mem64HardCap, which memoryGrow64 and the constructors enforce), so
// a base of 2^48 or more is out of bounds, and for any other base and an
// end of at most 2^62 neither the sum nor memory.size less the sum wraps:
// the access is in bounds exactly when that difference is not negative,
// and it is below 2^48 then. One condition of plain arithmetic, rather
// than two comparisons joined by ||, keeps each check a single branch: in a
// function with tens of thousands of checks, gc's cost of placing phis
// grows with the number of its blocks. An end past 2^62 is the condition
//
//	m.memSize.Load() < end || uint64(base) > m.memSize.Load()-end
//
// so no base however close to 2^64 passes (memory.size only grows between
// the two loads, which keeps the second comparison from wrapping). A constant base folds into end
// (`m.memSize.Load() < end`), and an end past 2^64 is always out of
// bounds. An end of largeConstThreshold or more is read from the _consts
// table, like memOffsetExpr's constants.
func (em *ssaEmitter) memExactBound(v *ssa.Value, emit func(*ssa.Value) (ast.Expr, error)) (ast.Expr, error) {
	if !em.mem64 {
		return nil, nil
	}
	var elemType memElem
	offset := uint64(v.AuxInt)
	if spec, ok := loadSpec(v); ok {
		elemType = spec.elemType
	} else if spec, ok := storeSpec(v); ok {
		elemType = spec.elemType
	} else if v.Op == ssa.OpAtomicCall {
		spec, off, ok := em.atomicInlineAccess(v)
		if !ok {
			return nil, nil
		}
		elemType, offset = spec.elemType, off
	} else {
		return nil, nil
	}
	end, carry := bits.Add64(offset, elemType.size, 0)
	c := ssaConstBase64(v.Args[0])
	if c != nil && carry == 0 {
		end, carry = bits.Add64(end, uint64(c.AuxInt), 0)
	}
	if carry != 0 {
		return newID("true"), nil
	}
	large := end >= largeConstThreshold && em.t != nil
	memSize := func() ast.Expr {
		return &ast.CallExpr{Fun: &ast.SelectorExpr{X: em.fieldRef("memSize"), Sel: newID("Load")}}
	}
	if c != nil {
		endExpr := ast.Expr(uintLit(end))
		if large {
			endExpr = &ast.CallExpr{Fun: newID("uint64"), Args: []ast.Expr{em.constsIndexExpr(end)}}
		}
		return &ast.BinaryExpr{X: memSize(), Op: token.LSS, Y: endExpr}, nil
	}
	base, err := emit(v.Args[0])
	if err != nil {
		return nil, err
	}
	a := ast.Expr(&ast.CallExpr{Fun: newID("uint64"), Args: []ast.Expr{base}})
	if end <= 1<<62 {
		// base is a node of its own at each use.
		base2, err := emit(v.Args[0])
		if err != nil {
			return nil, err
		}
		endInt := ast.Expr(uintLit(end))
		if large {
			endInt = &ast.CallExpr{Fun: newID("int64"), Args: []ast.Expr{em.constsIndexExpr(end)}}
		}
		sum := &ast.CallExpr{Fun: newID("uint64"), Args: []ast.Expr{&ast.BinaryExpr{X: base2, Op: token.ADD, Y: endInt}}}
		return &ast.BinaryExpr{
			X: &ast.BinaryExpr{
				X:  a,
				Op: token.OR,
				Y:  &ast.ParenExpr{X: &ast.BinaryExpr{X: memSize(), Op: token.SUB, Y: sum}},
			},
			Op: token.GEQ,
			Y:  &ast.BinaryExpr{X: intLit(1), Op: token.SHL, Y: intLit(48)},
		}, nil
	}
	endExpr := ast.Expr(uintLit(end))
	if large {
		endExpr = &ast.CallExpr{Fun: newID("uint64"), Args: []ast.Expr{em.constsIndexExpr(end)}}
	}
	return &ast.BinaryExpr{
		X:  &ast.BinaryExpr{X: memSize(), Op: token.LSS, Y: endExpr},
		Op: token.LOR,
		Y: &ast.BinaryExpr{
			X:  a,
			Op: token.GTR,
			Y:  &ast.BinaryExpr{X: memSize(), Op: token.SUB, Y: endExpr},
		},
	}, nil
}

// alignmentTest is the test of (base+off)&mask, the bits of an address that an
// atomic access needs to be zero, in a block.
type alignmentTest struct {
	block     ssa.BlockID
	base      ssa.ValueID
	off, mask uint64
}

// alignmentTest returns the test that the inline atomic v of the block b needs,
// and false for any other value.
func (em *ssaEmitter) alignmentTest(b ssa.BlockID, v *ssa.Value) (alignmentTest, bool) {
	if v.Op != ssa.OpAtomicCall {
		return alignmentTest{}, false
	}
	spec, off, ok := em.atomicInlineAccess(v)
	mask := spec.elemType.size - 1
	if !ok || mask == 0 {
		return alignmentTest{}, false
	}
	return alignmentTest{block: b, base: memPeelCopies(v.Args[0]).ID, off: off & mask, mask: mask}, true
}

// alignedAtomics returns the inline atomics of f that run only after the same
// test of an earlier one. Functions with try regions keep every test, as in
// memGuardCoverage.
func (em *ssaEmitter) alignedAtomics(f *ssa.Func) map[ssa.ValueID]bool {
	aligned := map[ssa.ValueID]bool{}
	first := map[alignmentTest]ssa.ValueID{} // the first in the block
	for _, b := range f.Blocks {
		for _, v := range b.Values {
			t, ok := em.alignmentTest(b.ID, v)
			if !ok {
				continue
			}
			if _, ok := first[t]; ok {
				aligned[v.ID] = true
			} else {
				first[t] = v.ID
			}
		}
	}
	if len(first) == 0 || len(f.TryRegions) > 0 {
		return nil
	}
	idom := ssa.Dominators(f)
	for t, id := range first {
		for b := idom[t.block]; b != nil && t.block != f.Entry.ID; b = idom[b.ID] {
			t.block = b.ID
			if _, ok := first[t]; ok {
				aligned[id] = true
				break
			}
		}
	}
	return aligned
}

// atomicAlignmentGuard returns the statement that traps where the address of
// the inline atomic v is not a multiple of its width,
//
//	if (base+offset)&3 != 0 {
//		panic(una{}) // trapStmt
//	}
//
// and nil for any other value and where the translation knows that it is one.
func (em *ssaEmitter) atomicAlignmentGuard(v *ssa.Value, emit func(*ssa.Value) (ast.Expr, error)) ([]ast.Stmt, error) {
	t, ok := em.alignmentTest(0, v)
	if !ok || em.aligned[v.ID] {
		return nil, nil
	}
	c := ssaConstBase(v.Args[0])
	if em.mem64 {
		c = ssaConstBase64(v.Args[0])
	}
	var cond ast.Expr
	if c != nil {
		if (uint64(c.AuxInt)+t.off)&t.mask == 0 {
			return nil, nil
		}
		cond = newID("true")
	} else {
		addr, err := emit(v.Args[0])
		if err != nil {
			return nil, err
		}
		if t.off != 0 {
			addr = &ast.ParenExpr{X: &ast.BinaryExpr{X: addr, Op: token.ADD, Y: uintLit(t.off)}}
		}
		cond = &ast.BinaryExpr{X: &ast.BinaryExpr{X: addr, Op: token.AND, Y: uintLit(t.mask)}, Op: token.NEQ, Y: intLit(0)}
	}
	// The assembly's stub calls the helper, and the body packages declare a name
	// for the type (memGuardDecls).
	em.useHelper("trapUnaligned")
	em.useHelper("unalignedAtomic")
	return []ast.Stmt{em.trapStmt(cond, "unalignedAtomic")}, nil
}

// emitAtomicInline renders an OpAtomicCall as an inline sync/atomic
// expression when the helper has an entry in atomicInlineSpecs and the
// op's static offset operand is the OpConst32 the lowering built
// (anything else — e.g. a future pass rewriting the operand — falls
// back to the helper call). Loads return the value expression; stores
// return the atomic.Store call expression, which the side-effect
// statement path wraps in an ExprStmt.
func (em *ssaEmitter) emitAtomicInline(v *ssa.Value, emitExpr func(*ssa.Value) (ast.Expr, error)) (ast.Expr, bool, error) {
	spec, offU, ok := em.atomicInlineAccess(v)
	if !ok {
		return nil, false, nil
	}
	baseExpr, err := emitExpr(v.Args[0])
	if err != nil {
		return nil, false, err
	}
	added := em.memPtrExpr(baseExpr, offU, v.Args[0])
	if spec.rmw != "" {
		expr, err := em.emitAtomicRmw(v, spec, added, emitExpr)
		return expr, err == nil, err
	}
	em.useImport("sync/atomic")
	ptr := &ast.CallExpr{
		Fun:  &ast.ParenExpr{X: &ast.StarExpr{X: newID(spec.elemType.name)}},
		Args: []ast.Expr{added},
	}
	atomicFn := &ast.SelectorExpr{X: newID("atomic"), Sel: newID(spec.fn)}
	if spec.isStore {
		valExpr, err := emitExpr(v.Args[2])
		if err != nil {
			return nil, false, err
		}
		return &ast.CallExpr{
			Fun:  atomicFn,
			Args: []ast.Expr{ptr, &ast.CallExpr{Fun: newID(spec.elemType.name), Args: []ast.Expr{valExpr}}},
		}, true, nil
	}
	loaded := &ast.CallExpr{Fun: atomicFn, Args: []ast.Expr{ptr}}
	return &ast.CallExpr{Fun: newID(spec.loadCast), Args: []ast.Expr{loaded}}, true, nil
}

// emitAtomicRmw renders a read-modify-write OpAtomicCall as a call of its
// pointer helper (see "Inline atomics" above), given the address expression
// the caller built:
//
//	int32(atomicRmwAddU32((*uint32)(<addr>), ui32(vN)))
//	int64(atomicRmwCmpxchgU32((*uint32)(<addr>), uint32(ui64(vE)), uint32(ui64(vR))))
//	int32(atomicRmwOrLane(<addr>, 0xff, ui32(vN)))
//
// A lane helper takes the byte address unconverted and the lane's mask.
func (em *ssaEmitter) emitAtomicRmw(v *ssa.Value, spec atomicInlineSpec, addr ast.Expr, emitExpr func(*ssa.Value) (ast.Expr, error)) (ast.Expr, error) {
	args := []ast.Expr{addr}
	switch spec.elemType {
	case elemUint8, elemUint16:
		args = append(args, uintLit(1<<(8*spec.elemType.size)-1))
	default:
		args[0] = &ast.CallExpr{
			Fun:  &ast.ParenExpr{X: &ast.StarExpr{X: newID(spec.operand)}},
			Args: []ast.Expr{addr},
		}
	}
	operands := v.Args[2:]
	if len(operands) != 1 && !spec.cmpxchg || len(operands) != 2 && spec.cmpxchg {
		return nil, fmt.Errorf("ssa emit: %v has %d operands", v.Aux, len(operands))
	}
	for _, o := range operands {
		e, err := emitExpr(o)
		if err != nil {
			return nil, err
		}
		args = append(args, em.atomicOperandExpr(e, o.Type, spec.operand))
	}
	em.useHelper(spec.rmw)
	call := &ast.CallExpr{Fun: em.helperRef(spec.rmw), Args: args}
	return &ast.CallExpr{Fun: newID(spec.loadCast), Args: []ast.Expr{call}}, nil
}

// atomicOperandExpr converts e, a wasm i32 or i64 operand, to the helper's
// unsigned operand type. The conversion goes through ui32/ui64 so that it
// is a run-time one: uint32 of a negative constant does not compile.
func (em *ssaEmitter) atomicOperandExpr(e ast.Expr, t ssa.Type, operand string) ast.Expr {
	helper := "ui32"
	if t == ssa.TypeI64 {
		helper = "ui64"
	}
	em.useHelper(helper)
	u := ast.Expr(&ast.CallExpr{Fun: em.helperRef(helper), Args: []ast.Expr{e}})
	if helper == "ui64" && operand == "uint32" {
		u = &ast.CallExpr{Fun: newID("uint32"), Args: []ast.Expr{u}}
	}
	return u
}
