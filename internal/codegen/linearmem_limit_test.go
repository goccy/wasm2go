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
		max    uint64 // Options.Memory64Max
		want   uint64
	}{
		{"no maximum", wasm.Limits{}, 0, memory64DefaultMax},
		{"no maximum, option", wasm.Limits{}, 1<<20 + 1, 1<<20 + 1<<16},
		{"maximum before the option", wasm.Limits{HasMax: true, Max: 3}, 1 << 20, 3 << 16},
		{"maximum of 0", wasm.Limits{HasMax: true}, 0, 0},
		{"largest reservation", wasm.Limits{HasMax: true, Max: pagesOfReservation}, 1 << 20, memReserveMax64},
		{"past it", wasm.Limits{HasMax: true, Max: pagesOfReservation + 1}, 0, memory64DefaultMax},
		{"past it, option", wasm.Limits{HasMax: true, Max: pagesOfReservation + 1}, 1 << 20, 1 << 20},
		{"all of the addresses", wasm.Limits{HasMax: true, Max: 1 << 48}, 0, memory64DefaultMax},
	} {
		mod := &wasm.Module{Memories: []wasm.MemoryType{{Limits: c.limits, Is64: true}}}
		if got := memory64Limit(mod, Options{Memory64Max: c.max}); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}
