package helpers

import "testing"

// TestPageCallsDoNotAllocate requires that the calls of Windows for pages have
// nothing in the heap: a garbage collection can free what only the arguments of
// such a call refer to, and the arguments themselves.
func TestPageCallsDoNotAllocate(t *testing.T) {
	allocations := testing.AllocsPerRun(10, func() {
		mem, err := reservePages(1 << 16)
		if err != nil {
			t.Fatal(err)
		}
		for _, call := range []func([]byte) error{openPages, closePages, unmapPages} {
			if err := call(mem); err != nil {
				t.Fatal(err)
			}
		}
	})
	if allocations != 0 {
		t.Errorf("the calls allocate %v times", allocations)
	}
}
