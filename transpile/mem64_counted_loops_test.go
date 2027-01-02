package transpile_test

import (
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// TestMem64CountedLoops runs the loops of cg_mem64_counted_loops up to the last
// bytes of memory and past them, with counts and steps that wrap, as Go bodies
// and as assembly: a loop traps if one of its iterations leaves memory, what it
// did before the trap has happened, and a loop that ends first does not trap.
func TestMem64CountedLoops(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		opts transpile.Options
	}{
		{name: "asm"},
		{name: "pure", opts: transpile.Options{PureOnly: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runMem64(t, buildMem64With(t, "cg_mem64_counted_loops.wat", mem64CountedLoopsMain, tc.opts))
			if got != "done" {
				t.Errorf("got, not as wanted:\n%s", strings.TrimSuffix(got, "done"))
			}
		})
	}
}

// TestMem64LoopAtTheLimit runs a loop that always traps. Its first address is
// 2^32 - 4*8 plus a part that the code before the loop has compared with 0: the
// lowest one that is too large. An entry that compared with it by >= would compare
// a constant with itself, which gc knows to be true. The store before the loop is
// not seen if the load before it traps.
func TestMem64LoopAtTheLimit(t *testing.T) {
	t.Parallel()
	bin := testfixture.WasmOf(t, `(module
  (memory i64 1)
  (func (export "atTheLimit") (param $p i64) (param $x i64) (result i64)
    (local $s i64) (local $i i64)
    (local.set $s (i64.load (local.get $p)))
    (i64.store (i64.const 64) (i64.const 7))
    (if (i64.eqz (local.get $x))
      (then
        (loop $l
          (local.set $s (i64.add (local.get $s)
            (i64.load (i64.add (i64.add (local.get $x) (i64.const 4294967264)) (i64.shl (local.get $i) (i64.const 3))))))
          (br_if $l (i64.ne (local.tee $i (i64.add (local.get $i) (i64.const 1))) (i64.const 5)))))
      (else (unreachable)))
    (local.get $s))
  (func (export "load") (param $p i64) (result i64) (i64.load (local.get $p))))`)
	const main = `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
	for _, p := range []int64{65535, 0} {
		func() {
			defer func() { fmt.Println(recover(), m.Load(64)) }()
			m.AtTheLimit(p, 0)
		}()
	}
}
`
	const want = "wasm: memory access out of bounds 0\nwasm: memory access out of bounds 7"
	for _, pure := range []bool{false, true} {
		if got := runMem64(t, buildMem64Bin(t, bin, main, transpile.Options{PureOnly: pure})); got != want {
			t.Errorf("pure=%v: got %s, want %s", pure, got, want)
		}
	}
}

// mem64CountedLoopsMain prints the calls that do not give what it wants. It runs
// them with memory at its minimum and at its maximum, which is the reservation's
// limit.
const mem64CountedLoopsMain = `	const oob = "wasm: memory access out of bounds"
	m := pkg.New()
	want := func(name string, want any, f func() any) {
		var got any
		func() {
			defer func() {
				if r := recover(); r != nil {
					got = fmt.Sprint(r)
				}
			}()
			got = f()
		}()
		if got != want {
			fmt.Printf("%s: %v, want %v\n", name, got, want)
		}
	}
	for _, pages := range []int64{2, 8} {
		m.Grow(pages - 2)
		end := pages * 65536
		for i := int64(0); i < 32; i++ { // 1 ... 32, up to the end
			m.Store(end-256+8*i, i+1)
		}
		const first = -256 // the address of the 1, from the end

		sum := func(p, n int64) func() any { return func() any { return m.Sum(p, n) } }
		want("sum to the end", int64(32*33/2), sum(end+first, 32))
		want("sum of one", int64(32), sum(end-8, 1))
		want("sum past the end", oob, sum(end+first, 33))
		want("sum from past the end", oob, sum(end, 1))
		want("sum from -8", oob, sum(-8, 2))
		want("sum that wraps the counter", oob, sum(0, 0))
		want("sum whose length wraps", oob, sum(0, 1<<61+1))

		sum32 := func(p int64, n int32) func() any { return func() any { return m.Sum32(p, n) } }
		want("sum32 to the end", int64(32*33/2), sum32(end+first, 32))
		want("sum32 past the end", oob, sum32(end+first, 33))
		want("sum32 that wraps the counter", oob, sum32(0, 0))

		records := func(p, i, e int64) func() any { return func() any { return m.Records(p, i, e) } }
		want("records to the end", int64(26+29+32), records(end-56, 0, 72))
		want("records from a negative index", int64(26+29+32), records(end-32, -24, 48))
		want("records past the end", oob, records(end-48, 0, 72))
		want("records that miss the end by 8", oob, records(0, 0, 80))
		want("records that miss the end by 2", oob, records(0, 0, 74))

		records32 := func(p int64, i, e int32) func() any { return func() any { return m.Records32(p, i, e) } }
		want("records32 to the end", int64(31+32<<32+32), records32(end-16, 0, 36))
		want("records32 from a negative index", int64(31+32<<32+32), records32(end-16, -12, 24))
		want("records32 whose index wraps", int64(31+32<<32+32), records32(end-16, 0x7ffffff4, -0x7fffffe8))
		want("records32 past the end", oob, records32(end-12, 0, 36))
		want("records32 that miss the end by 2", oob, records32(0, 0, 38))

		pairs := func(p int64) func() any { return func() any { return m.Pairs(p) } }
		want("pairs to the end", int64((17^18)+(19^20)+(21^22)+(23^24)+(25^26)+(27^28)+(29^30)+(31^32)), pairs(end-128))
		want("pairs past the end", oob, pairs(end-120))
		want("pairs from -8", oob, pairs(-8))

		dropped := func(p, n int64) func() any { return func() any { return m.Dropped(p, n) } }
		want("dropped once", int64(32), dropped(end-16, 0))
		want("dropped twice", oob, dropped(8, 1))
		want("dropped until the address wraps", oob, dropped(8, 1<<32))

		m.Store(end-8, 0)
		want("until a zero", int64(30+31), func() any { return m.Until(end-24, 4) })
		want("until the count", int64(30+31), func() any { return m.Until(end-24, 2) })
		want("dividing", "wasm: integer divide by zero", func() any { return m.Dividing(end-16, 3) })
		want("once", int64(31), func() any { return m.Once(end-16, 5, 5) })
		want("once past the end", oob, func() any { return m.Once(end-16, 5, 3) })

		vectors := func(p, n int64) func() any { return func() any { return m.Vectors(p, n) } }
		want("vectors to the end", int64(28+29+30+31), vectors(end-40, 2))
		want("vectors past the end", oob, vectors(end-40, 3))
		want("vectors from -8", oob, vectors(-8, 1))
		want("vectors from far away", oob, vectors(1<<40, 1))
		want("vector at the end", int64(30+31), func() any { return m.Vector(end - 24) })
		want("vector from -8", oob, func() any { return m.Vector(-8) })

		want("dropped8 to the end", int64(0), func() any { return m.Dropped8(end - 64) })
		if pages == 8 { // where the end is that of the reservation
			want("dropped8 past the end", oob, func() any { return m.Dropped8(end - 56) })
		}

		m.Store(0, 0)
		want("storing", oob, func() any { return m.Storing(end-16, 5, 0) })
		want("storing, until the trap", int64(4), func() any { return m.Load(0) })
		m.Store(0, 5)
		m.Store(8, 6)
		want("backwards", int64(11), func() any { return m.Backwards(8, 2) })
		want("backwards past 0", oob, func() any { return m.Backwards(8, 3) })

		want("lowest", int64(30*31), func() any { return m.Lowest(end - 24) })
		for _, p := range []int64{end - 16, end, -8, -16} {
			want(fmt.Sprint("lowest ", p), oob, func() any { return m.Lowest(p) })
		}
		want("far", oob, func() any { return m.Far(0) })
		want("between", oob,func() any { return m.Between(-8, 16) })
		want("between, the store", int64(6), func() any { return m.Load(16) })
		m.Store(24, 0)
		want("droppedFirst at the end", int64(31), func() any { return m.DroppedFirst(end-16, 32) })
		want("droppedFirst from -8", oob, func() any { return m.DroppedFirst(-8, 24) })
		if pages == 8 { // where the end is that of the reservation
			want("droppedFirst past the end", oob, func() any { return m.DroppedFirst(end-8, 24) })
		}
		want("droppedFirst, no store", int64(0), func() any { return m.Load(24) })
		for name, f := range map[string]func(p, q int64) int64{
			"past":    func(p, q int64) int64 { return m.Past(p, q, 524272) },
			"tooMany": m.TooMany, "fromLargest": m.FromLargest,
			"tooManyFor": func(p, q int64) int64 { return m.TooManyFor(p, q, 65537) },
		} {
			want(name, oob, func() any { return f(0, 24) })
			want(name+", the store", int64(7), func() any { return m.Load(24) })
			m.Store(24, 0)
			want(name+" after a load that traps", oob, func() any { return f(end, 24) })
			want(name+", no store", int64(0), func() any { return m.Load(24) })
		}
		for _, p := range []int64{1, 1 << 40, -1} {
			want(fmt.Sprint("allBytes ", p), oob, func() any { return m.AllBytes(p) })
		}
		if pages == 8 {
			sum := int64(0)
			for i := int64(0); i < end; i += 8 {
				for x := uint64(m.Load(i)); x != 0; x >>= 8 {
					sum += int64(x & 255)
				}
			}
			want("allBytes", sum, func() any { return m.AllBytes(0) })
		} else {
			want("allBytes", oob, func() any { return m.AllBytes(0) })
		}
		want("stores", oob, func() any { m.Stores(-8, 9); return nil })
		want("stores, the first one", int64(9), func() any { return m.Load(0) })
	}
	fmt.Println("done")
`
