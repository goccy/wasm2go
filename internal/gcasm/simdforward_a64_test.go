package gcasm

import (
	"fmt"
	"strings"
	"testing"
)

// TestForwardFromFirstRegister loads one value into several registers, from a
// slot of the stack and from a pair of integer registers. The first load stays,
// and the others become copies of the register that it is in: of several registers
// with the value it is always the same one that is copied.
func TestForwardFromFirstRegister(t *testing.T) {
	var slot, pair strings.Builder
	for n := 1; n < 8; n++ {
		fmt.Fprintf(&slot, "\tFMOVQ 16(RSP), F%d\n", n)
		fmt.Fprintf(&pair, "\tWORD $0x%08x // fmov d%d, x10\n\tWORD $0x%08x // mov v%d.d[1], x11\n", n, n, n, n)
	}
	for _, tt := range []struct {
		name, body string
		forward    func(string) string
	}{
		{"slot", slot.String(), a64ForwardSimdSlots},
		{"pair", pair.String(), a64ForwardPairTransfers},
	} {
		got := tt.forward(tt.body)
		for n := 2; n < 8; n++ {
			if want := fmt.Sprintf("// mov v%d.16b, v1.16b", n); !strings.Contains(got, want) {
				t.Errorf("%s: no %q in\n%s", tt.name, want, got)
			}
		}
	}
}
