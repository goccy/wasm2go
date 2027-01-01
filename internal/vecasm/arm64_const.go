package vecasm

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"sync"

	"github.com/goccy/wasm2go/internal/ssa"
)

// repeated has the instruction for each pattern of 64 bits that one can write
// into both halves of a vector register.
var repeated = sync.OnceValue(func() map[uint64]uint32 {
	all := map[uint64]uint32{}
	add := func(op uint32, pattern func(k uint64) uint64) {
		for k := range uint64(256) {
			if x := pattern(k); all[x] == 0 {
				all[x] = op | uint32(k>>5)<<16 | uint32(k&31)<<5
			}
		}
	}
	// both adds the one that writes the pattern and the one for its contrary.
	both := func(op uint32, pattern func(k uint64) uint64) {
		add(op, pattern)
		add(op|1<<29, func(k uint64) uint64 { return ^pattern(k) })
	}
	words := func(x uint64) uint64 { return x<<32 | x }
	halves := func(x uint64) uint64 { return words(x<<16 | x) }

	add(0x4F00E400, func(k uint64) uint64 { return halves(k<<8 | k) })
	for shift := range uint32(2) {
		both(0x4F008400|shift<<13, func(k uint64) uint64 { return halves(k << (8 * shift)) })
	}
	for shift := range uint32(4) {
		both(0x4F000400|shift<<13, func(k uint64) uint64 { return words(k << (8 * shift)) })
	}
	both(0x4F00C400, func(k uint64) uint64 { return words(k<<8 | 0xFF) })
	both(0x4F00D400, func(k uint64) uint64 { return words(k<<16 | 0xFFFF) })
	// Each bit stands for a byte.
	add(0x6F00E400, func(k uint64) (x uint64) {
		for ; k != 0; k &= k - 1 {
			x |= 0xFF << (8 * bits.TrailingZeros64(k))
		}
		return x
	})
	// Floats with a sign, 4 bits of the fraction, and 2 bits of the exponent, whose
	// other bits are the third one again and again, the highest one its contrary.
	add(0x4F00F400, func(k uint64) uint64 {
		third := k >> 6 & 1
		return words(k>>7<<31 | (third^1)<<30 | third*0x1F<<25 | k&63<<19)
	})
	add(0x6F00F400, func(k uint64) uint64 {
		third := k >> 6 & 1
		return k>>7<<63 | (third^1)<<62 | third*0xFF<<54 | k&63<<48
	})
	return all
})

// constant sets d to c.
func (w *writer) constant(c constant, d reg) {
	if d < vec0 {
		w.op("MOVD", imm(c.lo), d.String())
		return
	}
	lo, same := c.lo, c.hi == c.lo
	switch c.kind {
	case ssa.TypeF32:
		lo, same = lo<<32|lo, true
	case ssa.TypeF64:
		same = true
	}
	if op := repeated()[lo]; op != 0 && same {
		w.word(op, d, 0, 0)
		return
	}
	switch {
	case same && lo>>32 == lo&(1<<32-1) && lo>>48 == lo&(1<<16-1):
		w.op("MOVD", imm(lo&(1<<16-1)), scratch.String())
		w.op("VDUP", scratch.String(), fmt.Sprintf("V%d.H8", d-vec0))
	case same && lo>>32 == lo&(1<<32-1):
		w.op("MOVD", imm(lo&(1<<32-1)), scratch.String())
		w.op("VDUP", scratch.String(), fmt.Sprintf("V%d.S4", d-vec0))
	case c.hi == 0 || c.kind == ssa.TypeF64:
		w.op("MOVD", imm(lo), scratch.String())
		w.op("FMOVD", scratch.String(), d.String()) // clears the upper half
	default:
		w.op("VMOVQ", w.data(binary.LittleEndian.AppendUint64(binary.LittleEndian.AppendUint64(nil, lo), c.hi)), fmt.Sprintf("V%d", d-vec0))
	}
}
