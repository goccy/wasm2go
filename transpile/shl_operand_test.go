package transpile_test

import (
	"fmt"
	"os"
	"os/exec"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// A shift takes its count modulo the width, a negative constant too, also in
// a function with vectors, whose constants are written with their types.
func TestShiftByNegativeConstantBesideVectors(t *testing.T) {
	wat := "(module (memory 1)"
	for _, f := range []struct{ name, typ, vector, op, count string }{
		{"shl32", "i32", "i32x4", "shl", "-1"},
		{"shrs32", "i32", "i32x4", "shr_s", "-30"},
		{"shru32", "i32", "i32x4", "shr_u", "-2147483648"},
		{"shl64", "i64", "i64x2", "shl", "-3"},
		{"shrs64", "i64", "i64x2", "shr_s", "-58"},
		{"shru64", "i64", "i64x2", "shr_u", "-60"},
	} {
		wat += fmt.Sprintf(`
  (func (export "%[1]s") (param %[2]s) (result %[2]s)
    (v128.store (i32.const 0) (%[3]s.splat (local.get 0)))
    (%[2]s.%[4]s (local.get 0) (%[2]s.const %[5]s)))`, f.name, f.typ, f.vector, f.op, f.count)
	}
	dir := buildMem64Bin(t, testfixture.WasmOf(t, wat+")"), `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
	fmt.Println(m.Shl32(3), m.Shrs32(-8), m.Shru32(-2))
	fmt.Println(m.Shl64(5), m.Shrs64(-256), m.Shru64(-1))
}
`, transpile.Options{})
	want := "-2147483648 -2 -2\n-6917529027641081856 -4 1152921504606846975"
	if got := runMem64(t, dir); got != want {
		t.Fatalf("results =\n%s\nwant\n%s", got, want)
	}
}

// The count of a shift in the address of a vector load is taken modulo 64
// also where the load and its address are made one function: 8 shifted by
// -3, as by 61, is 0.
func TestVectorLoadAtAddressShiftedByNegativeConstant(t *testing.T) {
	dir := buildMem64Bin(t, testfixture.WasmOf(t, `(module (memory i64 1)
  (data (i64.const 16) "\2a")
  (func (export "load") (param i64 i64) (result i32)
    (i32x4.extract_lane 0
      (v128.load (i64.add (local.get 0) (i64.shl (local.get 1) (i64.const -3)))))))`), `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	fmt.Println(pkg.New().Load(16, 8))
}
`, transpile.Options{})
	if got := runMem64(t, dir); got != "42" {
		t.Fatalf("the load gives %s, want 42", got)
	}
}

// A 32-bit add, or or xor with a left shift by a variable count as an
// operand compiles for arm64 and keeps 32-bit wrapping arithmetic. The
// first three exports are the shape that makes the arm64 Go compiler
// panic when they are emitted as 32-bit operations.
func TestShlOperandOfAdd32CompilesForArm64(t *testing.T) {
	dir := buildMem64Main(t, "cg_shl_operand_arm64.wasm", `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
	mem := m.Memory()
	mem[8] = 0x00 // word at 8: bit 6 clear, bit 14 set
	mem[9] = 0x40
	mem[32] = 5 // count byte, not selected while bit 6 is clear
	fmt.Println(m.Add(8, 32, 7), m.Or(8, 32, 7), m.Xor(8, 32, 7))
	fmt.Println(m.AddShl(1, 3, 4), m.OrShl(1, 3, 4), m.XorShl(1, 3, 4))
	// The shifted-out bit and the carry out of bit 31 are dropped.
	fmt.Println(m.AddShl(-2147483648, 1, 31), m.AddShl(5, -1, 31), m.OrShl(1, -1, 33), m.XorShl(-1, 1, 31))
}
`, transpile.Options{PureOnly: true})
	want := "2 1 0\n49 49 49\n0 -2147483643 -1 2147483647"
	if got := runMem64(t, dir); got != want {
		t.Fatalf("results =\n%s\nwant\n%s", got, want)
	}
	cmd := exec.Command("go", "build", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOARCH=arm64", "GOOS=linux")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build for arm64: %v\n%s", err, out)
	}
}
