package helpers

import (
	"encoding/binary"
	"sync"
	"testing"
	"unsafe"
)

// The read-modify-write helpers on a pointer, which the emitter calls with a
// pointer it computed in line. Codegen selects them by name, so only a test
// links them. Each case seeds 8 bytes with a pattern, applies one op at one
// position, and compares the old value and all 8 bytes with a model computed
// on the bytes directly.

// ptrRmwOps are the ops by name, with the model of what they store.
var ptrRmwOps = []struct {
	name  string
	apply func(old, v uint64) uint64
}{
	{"add", func(o, v uint64) uint64 { return o + v }},
	{"sub", func(o, v uint64) uint64 { return o - v }},
	{"and", func(o, v uint64) uint64 { return o & v }},
	{"or", func(o, v uint64) uint64 { return o | v }},
	{"xor", func(o, v uint64) uint64 { return o ^ v }},
	{"xchg", func(_, v uint64) uint64 { return v }},
}

// ptrRmw calls the helper of op for an access of size bytes at p.
func ptrRmw(op string, size int, p unsafe.Pointer, v uint64) uint64 {
	switch size {
	case 1, 2:
		mask := uint32(1)<<(8*size) - 1
		fns := map[string]func(unsafe.Pointer, uint32, uint32) uint32{
			"add": atomicRmwAddLane, "sub": atomicRmwSubLane, "and": atomicRmwAndLane,
			"or": atomicRmwOrLane, "xor": atomicRmwXorLane, "xchg": atomicRmwXchgLane,
		}
		return uint64(fns[op](p, mask, uint32(v)))
	case 4:
		fns := map[string]func(*uint32, uint32) uint32{
			"add": atomicRmwAddU32, "sub": atomicRmwSubU32, "and": atomicRmwAndU32,
			"or": atomicRmwOrU32, "xor": atomicRmwXorU32, "xchg": atomicRmwXchgU32,
		}
		return uint64(fns[op]((*uint32)(p), uint32(v)))
	default:
		fns := map[string]func(*uint64, uint64) uint64{
			"add": atomicRmwAddU64, "sub": atomicRmwSubU64, "and": atomicRmwAndU64,
			"or": atomicRmwOrU64, "xor": atomicRmwXorU64, "xchg": atomicRmwXchgU64,
		}
		return fns[op]((*uint64)(p), v)
	}
}

// ptrCmpxchg calls the compare-exchange helper for an access of size bytes.
func ptrCmpxchg(size int, p unsafe.Pointer, expected, replacement uint64) uint64 {
	switch size {
	case 1, 2:
		return uint64(atomicRmwCmpxchgLane(p, uint32(1)<<(8*size)-1, uint32(expected), uint32(replacement)))
	case 4:
		return uint64(atomicRmwCmpxchgU32((*uint32)(p), uint32(expected), uint32(replacement)))
	default:
		return atomicRmwCmpxchgU64((*uint64)(p), expected, replacement)
	}
}

const ptrPattern = 0x8899aabbccddeeff

// ptrWord returns an 8-byte aligned buffer holding the pattern.
func ptrWord() *[2]uint64 {
	w := new([2]uint64)
	w[0], w[1] = ptrPattern, ptrPattern
	return w
}

// ptrModel applies store to the size bytes at off of the pattern and
// returns the old value and the 8 bytes after.
func ptrModel(size, off int, store func(old uint64) uint64) (uint64, uint64) {
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], ptrPattern)
	var old uint64
	for i := size - 1; i >= 0; i-- {
		old = old<<8 | uint64(b[off+i])
	}
	next := store(old)
	for i := range size {
		b[off+i] = byte(next >> (8 * i))
	}
	return old, binary.LittleEndian.Uint64(b[:])
}

func TestAtomicRmwPtrMatrix(t *testing.T) {
	values := []uint64{0, 1, 0x7f, 0x80, 0xff, 0x100, 0xffff, 0x8000_0001, 0xffff_ffff_ffff_ffff}
	for _, size := range []int{1, 2, 4, 8} {
		for off := 0; off < 8; off += size {
			for _, op := range ptrRmwOps {
				for _, v := range values {
					w := ptrWord()
					p := unsafe.Add(unsafe.Pointer(w), off)
					got := ptrRmw(op.name, size, p, v)
					mask := uint64(1)<<(8*size) - 1
					if size == 8 {
						mask = ^uint64(0)
					}
					wantOld, wantMem := ptrModel(size, off, func(o uint64) uint64 { return op.apply(o, v&mask) & mask })
					if got != wantOld || w[0] != wantMem || w[1] != ptrPattern {
						t.Errorf("%s size %d off %d v %#x: old %#x mem %#x (next %#x), want old %#x mem %#x",
							op.name, size, off, v, got, w[0], w[1], wantOld, wantMem)
					}
				}
			}
		}
	}
}

func TestAtomicCmpxchgPtrMatrix(t *testing.T) {
	for _, size := range []int{1, 2, 4, 8} {
		mask := uint64(1)<<(8*size) - 1
		if size == 8 {
			mask = ^uint64(0)
		}
		for off := 0; off < 8; off += size {
			cur, _ := ptrModel(size, off, func(o uint64) uint64 { return o })
			// expected with bits above the access set: the helper wraps
			// it, so the swap takes place.
			above := cur | ^mask
			for _, c := range []struct {
				expected uint64
				hit      bool
			}{{cur, true}, {above, true}, {cur ^ 1, false}} {
				w := ptrWord()
				p := unsafe.Add(unsafe.Pointer(w), off)
				got := ptrCmpxchg(size, p, c.expected, 0x5a5a5a5a5a5a5a5a)
				wantOld, wantMem := ptrModel(size, off, func(o uint64) uint64 {
					if c.hit {
						return 0x5a5a5a5a5a5a5a5a & mask
					}
					return o
				})
				if got != wantOld || w[0] != wantMem || w[1] != ptrPattern {
					t.Errorf("cmpxchg size %d off %d expected %#x: old %#x mem %#x, want old %#x mem %#x",
						size, off, c.expected, got, w[0], wantOld, wantMem)
				}
			}
		}
	}
}

// TestAtomicRmwLaneContention adds to every byte lane and both 16-bit
// lanes of words from several goroutines at once: an update of one lane
// must neither be lost nor disturb its neighbours.
func TestAtomicRmwLaneContention(t *testing.T) {
	const workers, rounds = 4, 2000
	w := new([2]uint64)
	base := unsafe.Pointer(w)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range rounds {
				for off := range 4 {
					atomicRmwAddLane(unsafe.Add(base, off), 0xff, 1)
				}
				atomicRmwAddLane(unsafe.Add(base, 8), 0xffff, 1)
				atomicRmwSubLane(unsafe.Add(base, 10), 0xffff, 1)
			}
		})
	}
	wg.Wait()
	b := (*[16]byte)(base)
	for off := range 4 {
		if want := byte(workers * rounds % 256); b[off] != want {
			t.Errorf("byte lane %d = %d, want %d", off, b[off], want)
		}
	}
	if got, want := binary.LittleEndian.Uint16(b[8:]), uint16(workers*rounds); got != want {
		t.Errorf("16-bit lane 8 = %d, want %d", got, want)
	}
	if got, want := binary.LittleEndian.Uint16(b[10:]), uint16(0x10000-workers*rounds); got != want {
		t.Errorf("16-bit lane 10 = %#x, want %#x", got, want)
	}
}
