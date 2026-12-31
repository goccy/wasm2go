package pass

import (
	"testing"

	"github.com/goccy/wasm2go/internal/ssa"
)

// TestHideKnownAddresses: the constant of a comparison is hidden where an
// access that only equal values reach has a constant address from it, and that
// with its offset is large.
func TestHideKnownAddresses(t *testing.T) {
	const threshold, limit = 4096, 1 << 24
	const at = 16777000 // 216 below the limit
	type build = func(b *ssa.FuncBuilder, x *ssa.Value) *ssa.Value
	itself := func(_ *ssa.FuncBuilder, x *ssa.Value) *ssa.Value { return x }
	const32 := func(c int32, op ssa.Op) build {
		return func(b *ssa.FuncBuilder, x *ssa.Value) *ssa.Value {
			return b.NewValue(op, ssa.TypeI32, x, b.Const32(c))
		}
	}
	aboveLimit := func(b *ssa.FuncBuilder, x *ssa.Value) *ssa.Value {
		return b.NewValue(ssa.OpAdd64, ssa.TypeI64, b.NewValueAux(ssa.OpHelperCall, ssa.TypeI64, "i64_extend_i32_s", x), b.Const64(limit))
	}
	lowHalf := func(b *ssa.FuncBuilder, x *ssa.Value) *ssa.Value {
		return b.NewValueAux(ssa.OpHelperCall, ssa.TypeI32, "i32_wrap_i64", x)
	}
	for _, tc := range []struct {
		name     string
		typ      ssa.Type // TypeI32 if not given
		op       ssa.Op   // of the comparison; OpEq32 if not given
		c        int64    // what x or compared(x) is compared with
		compared build    // itself if not given
		addr     build    // itself if not given
		offset   int64
		reach    string // where the access is: "equal" if not given
		mem32    bool   // the memory of a module without 64-bit addresses
		hidden   bool
	}{
		{name: "at the limit", c: at, offset: 216, hidden: true},
		{name: "below it", c: at, offset: 215},
		{name: "without an offset", c: limit, hidden: true},
		{name: "an offset that is hidden itself", c: at, offset: threshold},
		{name: "an address above 1<<31", c: -5, hidden: true},
		{name: "not equal", op: ssa.OpNe32, c: limit, hidden: true},
		{name: "the other way", c: limit, reach: "other"},
		{name: "after both ways", c: limit, reach: "join"},
		{name: "in a block further on", c: limit, reach: "later", hidden: true},
		{name: "a sum", c: limit - 36, addr: const32(36, ssa.OpAdd32), hidden: true},
		{name: "a shifted sum", c: 40, addr: func(b *ssa.FuncBuilder, x *ssa.Value) *ssa.Value {
			return b.NewValue(ssa.OpShl32, ssa.TypeI32, b.NewValue(ssa.OpAdd32, ssa.TypeI32, x, b.Const32(3415737)), b.Const32(3))
		}, hidden: true},
		{name: "a sum compared", c: limit + 100, compared: const32(100, ssa.OpAdd32), hidden: true},
		{name: "a small sum compared", c: limit, compared: const32(1, ssa.OpAdd32)},
		{name: "a product compared", c: limit, compared: const32(3, ssa.OpMul32)},
		{name: "an address from another value", c: limit, addr: func(b *ssa.FuncBuilder, x *ssa.Value) *ssa.Value {
			return b.NewValue(ssa.OpAdd32, ssa.TypeI32, x, b.Param(1, ssa.TypeI32))
		}},
		{name: "a constant address", c: limit, addr: func(b *ssa.FuncBuilder, _ *ssa.Value) *ssa.Value { return b.Const32(limit) }},
		{name: "an index of 32 bits as an address of 64", c: limit, addr: func(b *ssa.FuncBuilder, x *ssa.Value) *ssa.Value {
			return b.NewValueAux(ssa.OpHelperCall, ssa.TypeI64, "i64_extend_i32_u", x)
		}, hidden: true},
		{name: "a signed index of 32 bits", c: 16, addr: aboveLimit, hidden: true},
		{name: "a negative one", c: -16, addr: aboveLimit},
		{name: "the low half of 64 bits", typ: ssa.TypeI64, op: ssa.OpEq64, c: 1<<32 + limit, addr: lowHalf, hidden: true},
		{name: "a small low half", typ: ssa.TypeI64, op: ssa.OpEq64, c: 1<<32 + 16, addr: lowHalf},
		{name: "64 bits", typ: ssa.TypeI64, op: ssa.OpEq64, c: 1 << 40, hidden: true},
		{name: "64 bits below the limit", typ: ssa.TypeI64, op: ssa.OpEq64, c: at, offset: 215},
		{name: "64 bits with addresses of 32", typ: ssa.TypeI64, op: ssa.OpEq64, c: limit, mem32: true, addr: func(b *ssa.FuncBuilder, x *ssa.Value) *ssa.Value {
			return b.NewValue(ssa.OpTrunc64To32, ssa.TypeI32, x)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.typ == 0 {
				tc.typ = ssa.TypeI32
			}
			if tc.op == 0 {
				tc.op = ssa.OpEq32
			}
			if tc.compared == nil {
				tc.compared = itself
			}
			if tc.addr == nil {
				tc.addr = itself
			}
			b := ssa.NewFuncBuilder("f", ssa.FuncSig{Params: []ssa.Type{tc.typ, tc.typ}})
			entry := b.NewBlock(ssa.BlockIf)
			equal, other := b.NewBlock(ssa.BlockPlain), b.NewBlock(ssa.BlockPlain)
			later, join := b.NewBlock(ssa.BlockPlain), b.NewBlock(ssa.BlockRet)
			b.SetEntry(entry)
			b.SetCurrent(entry)
			x := b.Param(0, tc.typ)
			addr := tc.addr(b, x)
			c := b.Const32(int32(tc.c))
			if tc.typ == ssa.TypeI64 {
				c = b.Const64(tc.c)
			}
			cmp := b.NewValue(tc.op, ssa.TypeBool, tc.compared(b, x), c)
			entry.Control = cmp
			if tc.op == ssa.OpNe32 {
				ssa.AddEdge(entry, other)
				ssa.AddEdge(entry, equal)
			} else {
				ssa.AddEdge(entry, equal)
				ssa.AddEdge(entry, other)
			}
			ssa.AddEdge(equal, later)
			ssa.AddEdge(later, join)
			ssa.AddEdge(other, join)
			switch tc.reach {
			case "":
				b.SetCurrent(equal)
			case "other":
				b.SetCurrent(other)
			case "later":
				b.SetCurrent(later)
			case "join":
				b.SetCurrent(join)
			}
			st := store(b, ssa.OpStore32, addr, tc.offset, b.Const32(7))
			f := b.Func()

			HideKnownAddresses(f, !tc.mem32, threshold, limit)

			if err := ssa.Verify(f); err != nil {
				t.Fatal(err)
			}
			if st.Args[0] != addr {
				t.Error("the address of the access changed")
			}
			got := cmp.Args[1]
			if !tc.hidden {
				if got != c {
					t.Errorf("the constant became %v", got.Op)
				}
				return
			}
			want := ssa.OpHiddenConst32
			if tc.typ == ssa.TypeI64 {
				want = ssa.OpHiddenConst64
			}
			if got.Op != want || got.AuxInt != tc.c || got.Type != tc.typ {
				t.Errorf("the constant became %v %d", got.Op, got.AuxInt)
			}
		})
	}
}
