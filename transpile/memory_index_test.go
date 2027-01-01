package transpile_test

import "testing"

// A module with one memory whose instructions name it all the same.
func TestExplicitMemoryIndex(t *testing.T) {
	t.Parallel()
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

// The index of a memory can have more bytes than it needs, and a type with a
// heap type can stand wherever a type can: the instruction ends after them.
func TestLongImmediates(t *testing.T) {
	section := func(id byte, contents string) string {
		return string([]byte{id, byte(len(contents))}) + contents
	}
	body := "\x00" +
		"\x41\x00\x41\x07\x41\x04\xfc\x0b\x80\x00" + // (memory.fill 0 (i32.const 0) (i32.const 7) (i32.const 4))
		"\x41\x04\x41\x00\x41\x04\xfc\x0a\x80\x00\x80\x80\x00" + // (memory.copy 0 0 (i32.const 4) (i32.const 0) (i32.const 4))
		"\x41\x08\x41\x00\x41\x01\xfc\x08\x00\x80\x00" + // (memory.init 0 0 (i32.const 8) (i32.const 0) (i32.const 1))
		"\x20\x00\x40\x80\x00" + // (memory.grow 0 (local.get 0))
		"\x3f\x80\x00\x6a" + // (memory.size 0)
		"\x41\x00\x28\x02\x05\x6a" + // (i32.load offset=5 (i32.const 0))
		"\xd0\x02\xd2\x00\x20\x00\x1c\x01\x63\x02\xd1\x6a" + // (ref.is_null (select (result (ref null 2)) (ref.null 2) (ref.func 0) (local.get 0)))
		"\x0f" + // (return), and what is never reached
		"\x02\x63\x02\xd0\x02\x0b\x1a" + // (drop (block (result (ref null 2)) (ref.null 2)))
		"\x1f\x63\x02\x00\xd0\x02\x0b\x1a" + // (drop (try_table (result (ref null 2)) (ref.null 2)))
		"\xd0\x02\xd0\x02\x41\x00\x1c\x01\x63\x02\x1a" + // (drop (select (result (ref null 2)) (ref.null 2) (ref.null 2) (i32.const 0)))
		"\x00\x0b"
	bin := []byte("\x00asm\x01\x00\x00\x00" +
		// The index 2 is the opcode of a block.
		section(1, "\x03\x60\x00\x00\x60\x00\x00\x60\x01\x7f\x01\x7f") + // (type (func)) (type (func)) (type (func (param i32) (result i32)))
		section(3, "\x01\x02") +
		section(5, "\x01\x00\x01") + // (memory 1)
		section(7, "\x01\x01f\x00\x00") +
		section(12, "\x01") +
		section(10, section(1, body)) + // one body
		section(11, "\x01\x01\x01a")) // (data "a")
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	fmt.Printf("%#x", pkg.F(pkg.New(), 1))
}
`
	requireOfEachLayout(t, bin, src, "0x6107070b")
}
