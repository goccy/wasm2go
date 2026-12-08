package transpile_test

import (
	"os"
	"os/exec"
	"testing"

	"github.com/goccy/wasm2go/transpile"
)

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
