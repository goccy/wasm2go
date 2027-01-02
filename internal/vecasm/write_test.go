package vecasm

import (
	"slices"
	"strings"
	"testing"
)

// TestTableByList requires a list, which is an indirect jump, for the tables whose
// cases are many and dense, and for no others.
func TestTableByList(t *testing.T) {
	t.Parallel()
	indirect := map[string]string{"amd64": "\tJMP R15\n", "arm64": "\tJMP (R27)\n"}
	const def = 0 // the block that is the default; the others are cases
	holes := func(entries int) []int {
		return append([]int{1, 2, 3, 4, 5, 6, 7, 8}, slices.Repeat([]int{def}, entries-8)...)
	}
	for name, c := range map[string]struct {
		to   []int
		list bool
	}{
		"no case":                      {nil, false},
		"one case":                     {[]int{1}, false},
		"seven cases":                  {[]int{1, 2, 3, 4, 5, 6, 7}, false},
		"seven cases and a hole":       {[]int{1, 2, 3, def, 4, 5, 6, 7}, false},
		"seven cases, one for two":     {[]int{1, 1, 2, 3, 4, 5, 6, 7}, false},
		"eight cases":                  {[]int{1, 2, 3, 4, 5, 6, 7, 8}, true},
		"eight cases, blocks repeated": {[]int{1, 2, 1, 2, 1, 2, 1, 2}, true},
		"eight cases in 32 numbers":    {holes(32), true},
		"eight cases in 33 numbers":    {holes(33), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for goarch, arch := range architectures {
				blocks := make([]*block, 9)
				for i := range blocks {
					blocks[i] = &block{id: i, term: new(inst)}
				}
				var to []*block
				for _, i := range c.to {
					to = append(to, blocks[i])
				}
				w := &writer{arch: arch, goals: make([]*block, len(blocks)), named: make([]bool, len(blocks))}
				w.instructions = arch.instructions(w)
				w.table(1, 2, to, blocks[def])
				if got := strings.Contains(w.String(), indirect[goarch]); got != c.list {
					t.Errorf("%s: a list: %v, want %v:\n%s", goarch, got, c.list, w.String())
				}
			}
		})
	}
}
