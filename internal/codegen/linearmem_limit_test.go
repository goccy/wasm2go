package codegen

import (
	"testing"

	"github.com/goccy/wasm2go/internal/wasm"
)

func TestMemory64Limit(t *testing.T) {
	const pagesOfReservation = memReserveMax64 >> 16
	for _, c := range []struct {
		name   string
		limits wasm.Limits
		want   uint64
	}{
		{"no maximum", wasm.Limits{}, 4 << 30},
		{"maximum", wasm.Limits{HasMax: true, Max: 3}, 3 << 16},
		{"maximum of 0", wasm.Limits{HasMax: true}, 0},
		{"largest reservation", wasm.Limits{HasMax: true, Max: pagesOfReservation}, memReserveMax64},
		{"past it", wasm.Limits{HasMax: true, Max: pagesOfReservation + 1}, 4 << 30},
		{"all of the addresses", wasm.Limits{HasMax: true, Max: 1 << 48}, 4 << 30},
	} {
		mod := &wasm.Module{Memories: []wasm.MemoryType{{Limits: c.limits, Is64: true}}}
		if got := memory64Limit(mod); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}
