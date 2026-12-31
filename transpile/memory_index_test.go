package transpile_test

import "testing"

// A module with one memory whose instructions name it all the same.
func TestExplicitMemoryIndex(t *testing.T) {
	// The function f stores 7 and adds what an i32.load, an i32.atomic.load and
	// a v128.load read there. wat2wasm leaves the index 0 out.
	bin := []byte("\x00asm\x01\x00\x00\x00" +
		"\x01\x06\x01\x60\x01\x7f\x01\x7f" + // (type (func (param i32) (result i32)))
		"\x03\x02\x01\x00" +
		"\x05\x03\x01\x00\x01" + // (memory 1)
		"\x07\x05\x01\x01f\x00\x00" +
		"\x0a\x25\x01\x23\x00" +
		"\x20\x00\x41\x07\x36\x42\x00\x04" + // (i32.store 0 offset=4 (local.get 0) (i32.const 7))
		"\x20\x00\x28\x42\x00\x04" + // (i32.load 0 offset=4 (local.get 0))
		"\x20\x00\xfe\x10\x42\x00\x04" + // (i32.atomic.load 0 offset=4 (local.get 0))
		"\x6a" +
		"\x20\x00\xfd\x00\x44\x00\x04" + // (v128.load 0 offset=4 (local.get 0))
		"\xfd\x1b\x00\x6a\x0b") // i32x4.extract_lane 0
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	fmt.Println(pkg.F(pkg.New(), 8))
}
`
	requireOfEachLayout(t, bin, src, "21")
}
