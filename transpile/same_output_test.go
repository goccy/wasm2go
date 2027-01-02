package transpile_test

import (
	"bytes"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/gcasm"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// sameOutputHalf is a function named by a number that converts to half precision,
// and then calls one helper or another. Only one of the two ways writes the first
// register of the conversion again before its call.
const sameOutputHalf = `
  (func (export "half%d") (param $f f32) (param $n i32) (result i32)
    (local $w i32) (local $twice i32) (local $bits i32) (local $h i32)
    (local.set $w (i32.reinterpret_f32 (local.get $f)))
    (local.set $twice (i32.add (local.get $w) (local.get $w)))
    (local.set $bits
      (i32.reinterpret_f32
        (f32.add
          (f32.mul (f32.mul (f32.abs (local.get $f)) (f32.const 0x1p+112)) (f32.const 0x1p-110))
          (f32.reinterpret_i32
            (i32.add
              (i32.and
                (i32.shr_u
                  (select (i32.const 0x71000000) (local.get $twice) (i32.le_u (local.get $twice) (i32.const 0x71000000)))
                  (i32.const 1))
                (i32.const 0x7f800000))
              (i32.const 0x07800000))))))
    (local.set $h
      (i32.or
        (if (result i32) (i32.gt_u (local.get $twice) (i32.const 0xff000000))
          (then (i32.const 0x7e00))
          (else
            (i32.add
              (i32.and (i32.shr_u (local.get $bits) (i32.const 13)) (i32.const 0x7c00))
              (i32.and (local.get $bits) (i32.const 0xfff)))))
        (i32.and (i32.shr_u (local.get $w) (i32.const 16)) (i32.const 0x8000))))
    (if (i32.and (local.get $h) (i32.const 1))
      (then
        (f32.store (i32.const 0) (f32.load (i32.const 4)))
        (memory.fill (i32.const 128) (local.get $h) (local.get $n)))
      (else (memory.copy (i32.const 128) (i32.const 64) (local.get $n))))
    (local.get $h))`

// TestSameOutputEachTime translates a module several times, and requires the same
// files with the same bytes of each translation, for both architectures.
func TestSameOutputEachTime(t *testing.T) {
	defer gcasm.SetArchs("amd64", "arm64")()
	var wat strings.Builder
	wat.WriteString(`(module
  (type $op (func (param i64 i64) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 64) "\01\02\03\04\05\06\07\08\09\0a\0b\0c\0d\0e\0f\10")
  (table funcref (elem $div $rem))
  (func $div (type $op) (i64.div_s (local.get 0) (local.get 1)))
  (func $rem (type $op) (i64.rem_u (local.get 0) (local.get 1)))
  (func (export "call") (param $i i32) (param $x i64) (param $y i64) (result i64)
    (call_indirect (type $op) (local.get $x) (local.get $y) (local.get $i)))
  (func (export "vectors") (param $p i32) (param $n i32)
    (loop $again
      (v128.store (local.get $p) (i32x4.add (v128.load (local.get $p)) (v128.load offset=16 (local.get $p))))
      (local.set $p (i32.add (local.get $p) (i32.const 16)))
      (br_if $again (local.tee $n (i32.sub (local.get $n) (i32.const 1))))))`)
	// Each is in a package of its own, which numbers the helpers it calls.
	for i := range 8 {
		fmt.Fprintf(&wat, sameOutputHalf, i)
	}
	wat.WriteString(")")
	bin := testfixture.WasmOf(t, wat.String())
	for name, opts := range map[string]transpile.Options{
		"default":    {},
		"StepBudget": {StepBudget: true}, // whose vectors are not in vecasm
	} {
		opts.Package, opts.OutputImportPath = "pkg", "example.com/pkg"
		opts = codegen.WithMultiPackageThreshold(opts, 64)
		var first map[string][]byte
		for range 5 {
			var main bytes.Buffer
			res, err := transpile.Transpile(bytes.NewReader(bin), &main, opts)
			if err != nil {
				t.Fatal(err)
			}
			all := map[string][]byte{"main": main.Bytes()}
			for _, set := range []map[string][]byte{res.Files, res.Sidecars, res.AuxFiles} {
				maps.Copy(all, set)
			}
			if first == nil {
				first = all
			}
			for file := range all {
				if !bytes.Equal(all[file], first[file]) {
					t.Fatalf("%s: another translation has another %s", name, file)
				}
			}
			if len(all) != len(first) {
				t.Fatalf("%s: another translation has %d files, not %d", name, len(all), len(first))
			}
		}
	}
}
