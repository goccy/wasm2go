package codegen

import (
	"go/parser"
	"testing"
)

// A shift takes the count modulo the number of bits, a negative one too.
func TestMatchShiftConst(t *testing.T) {
	fb := &fusedTreeBuilder{sc: &simdScalarizer{constBind: map[string]int32{"c": -1}}}
	for src, want := range map[string]int32{
		"uint(2)%32": 2, "uint(34)%32": 2, "uint(34)%64": 34, "uint(c)%32": 31, "uint(uint32(c))%64": 63,
	} {
		e, err := parser.ParseExpr(src)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := matchShiftConst(e, fb); !ok || got != want {
			t.Errorf("%s: %d, %v, want %d", src, got, ok, want)
		}
	}
}
