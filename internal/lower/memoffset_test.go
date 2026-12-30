package lower

import (
	"encoding/binary"
	"slices"
	"testing"

	"github.com/goccy/wasm2go/internal/wasm"
)

// An access to a 32-bit memory with an offset of more than 32 bits is refused:
// a plain load or store could reach what is mapped after the memory's
// reservation.
func TestOffsetOfMoreThan32Bits(t *testing.T) {
	zeros := make([]byte, 16)
	for _, access := range []struct {
		name          string
		before, after []byte // the instructions around the offset
	}{
		{"i32.load", []byte{wasm.OpI32Load, 2}, []byte{wasm.OpDrop}},
		{"i32.store", []byte{wasm.OpI32Const, 0, wasm.OpI32Store, 2}, nil},
		{"v128.load", []byte{0xfd, 0x00, 4}, []byte{wasm.OpDrop}},
		{"v128.store", slices.Concat([]byte{0xfd, 0x0c}, zeros, []byte{0xfd, 0x0b, 4}), nil},
		{"v128.load8_lane", slices.Concat([]byte{0xfd, 0x0c}, zeros, []byte{0xfd, 0x54, 0}), []byte{3, wasm.OpDrop}},
		{"i32.atomic.load", []byte{0xfe, 0x10, 2}, []byte{wasm.OpDrop}},
	} {
		for _, offset := range []uint64{0, 1<<32 - 1, 1 << 32, 1<<33 + 1<<16} {
			for _, is64 := range []bool{false, true} {
				address := wasm.ValI32
				if is64 {
					address = wasm.ValI64
				}
				body := append([]byte{0, wasm.OpLocalGet, 0}, access.before...) // without locals
				body = append(binary.AppendUvarint(body, offset), access.after...)
				mod := &wasm.Module{
					Types:     []wasm.FuncType{{Params: []wasm.ValType{address}}},
					Functions: []wasm.Function{{Body: append(body, wasm.OpEnd)}},
					Memories:  []wasm.MemoryType{{Limits: wasm.Limits{Min: 1, Is64: is64}, Is64: is64}},
				}
				_, err := LowerFunction(mod, 0, "f", testThrowSet(mod))
				if refused := offset >= 1<<32 && !is64; (err != nil) != refused {
					t.Errorf("%s, offset %d, 64-bit memory %v: got the error %v, want one: %v", access.name, offset, is64, err, refused)
				}
			}
		}
	}
}
