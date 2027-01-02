package transpile_test

import (
	"strings"
	"testing"

	"github.com/goccy/wasm2go/transpile"
)

// TestMem64LoopDeadLoad walks loops out of the reservation, over the guard
// pages, past a load gc deletes or moves: the load cannot be left to fault,
// because the store after it would then run at an address nothing checked.
// Both backends.
func TestMem64LoopDeadLoad(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts transpile.Options
	}{
		{name: "asm"},
		{name: "pure", opts: transpile.Options{PureOnly: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := strings.Split(runMem64(t, buildMem64With(t, "cg_mem64_loop_deadload.wat", mem64LoopDeadLoadMain, tc.opts)), "\n")
			if len(lines) != 6 {
				t.Errorf("%d results, want 6", len(lines))
			}
			for _, line := range lines {
				if !strings.HasSuffix(line, ": "+loopOOB) {
					t.Errorf("%s, want an out-of-bounds trap", line)
				}
			}
		})
	}
}

// mem64LoopDeadLoadMain drives cg_mem64_loop_deadload.
const mem64LoopDeadLoadMain = `	m := pkg.New()
	run := func(label string, f func() any) {
		defer func() {
			if r := recover(); r != nil {
				fmt.Printf("%s: trap %v\n", label, r)
			}
		}()
		fmt.Printf("%s: %v\n", label, f())
	}
	for _, n := range []int64{2, 256} {
		run(fmt.Sprintf("deadload %d", n), func() any { return m.Deadload(8, n, 7) })
		run(fmt.Sprintf("selfstore %d", n), func() any { m.Selfstore(8, n, 7); return "ok" })
		run(fmt.Sprintf("sunkload %d", n), func() any { return m.Sunkload(8, n) })
	}
`
