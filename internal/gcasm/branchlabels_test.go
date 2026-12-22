package gcasm

import (
	"regexp"
	"testing"
)

// TestBranchLabelName pins the label names: the shortest first, each
// distinct, each a lower-case letter followed by at least one lower-case
// letter or digit (the assembler names the register g with one letter).
func TestBranchLabelName(t *testing.T) {
	for i, want := range map[int]string{0: "a0", 35: "az", 36: "b0", 935: "zz", 936: "a00", 34631: "zzz", 34632: "a000"} {
		if got := branchLabelName(i); got != want {
			t.Errorf("branchLabelName(%d) = %q, want %q", i, got, want)
		}
	}
	shape := regexp.MustCompile(`^[a-z][a-z0-9]+$`)
	seen := map[string]int{}
	prev := ""
	for i := 0; i < 40000; i++ {
		name := branchLabelName(i)
		if !shape.MatchString(name) {
			t.Fatalf("branchLabelName(%d) = %q", i, name)
		}
		if j, dup := seen[name]; dup {
			t.Fatalf("branchLabelName(%d) = branchLabelName(%d) = %q", i, j, name)
		}
		seen[name] = i
		if len(name) < len(prev) {
			t.Fatalf("branchLabelName(%d) = %q is shorter than branchLabelName(%d) = %q", i, name, i-1, prev)
		}
		prev = name
	}
}
