package transpile_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// asmOverrideWat exports sumf(ptr, n) -> f32: the sum of n f32 values
// at ptr in linear memory.
const asmOverrideWat = `(module
  (memory (export "memory") 1)
  (func (export "sumf") (param $p i32) (param $n i32) (result f32)
    (local $acc f32)
    (block $done
      (loop $l
        (br_if $done (i32.le_s (local.get $n) (i32.const 0)))
        (local.set $acc (f32.add (local.get $acc) (f32.load (local.get $p))))
        (local.set $p (i32.add (local.get $p) (i32.const 4)))
        (local.set $n (i32.sub (local.get $n) (i32.const 1)))
        (br $l)))
    (local.get $acc)))
`

// Override bodies for the host baselines. Both follow the contract:
// arguments at l0+8 / l1+12 / r0+16 (FP), memory through the base and
// size registers the prologue loads, every access range checked
// against the size with the miss sent to ovr_oob, no calls.
const asmOverrideNeon = `	MOVWU	l0+8(FP), R1
	MOVW	l1+12(FP), R2
	FMOVS	$0.0, F0
	CMPW	$1, R2
	BLT	done
	LSL	$2, R2, R3
	ADD	R1, R3, R3
	CMP	R3, R21
	BLO	ovr_oob
	ADD	R20, R1, R1
loop:
	FMOVS	(R1), F1
	FADDS	F1, F0, F0
	ADD	$4, R1, R1
	SUBW	$1, R2, R2
	CBNZW	R2, loop
done:
	FMOVS	F0, r0+16(FP)
	RET
`

const asmOverrideSSE4 = `	MOVL	l0+8(FP), SI
	MOVL	l1+12(FP), CX
	XORPS	X0, X0
	TESTL	CX, CX
	JLE	done
	MOVL	CX, DX
	SHLQ	$2, DX
	ADDQ	SI, DX
	CMPQ	R15, DX
	JCS	ovr_oob
	ADDQ	R14, SI
loop:
	ADDSS	(SI), X0
	ADDQ	$4, SI
	DECL	CX
	JNZ	loop
done:
	MOVSS	X0, r0+16(FP)
	RET
`

const asmOverrideManifest = `{
  "version": 1,
  "memory64": false,
  "functions": [{
    "export": "sumf",
    "params": ["i32", "i32"],
    "result": "f32",
    "bodies": [
      {"arch": "arm64", "feature": "neon", "frame": 0, "file": "sumf_arm64_neon.s"},
      {"arch": "amd64", "feature": "sse4", "frame": 0, "file": "sumf_amd64_sse4.s"}
    ]
  }]
}
`

// asmOverrideDriver sums a few ranges through the export. With the
// "oob" argument it also calls the export once past the end of memory:
// the override contract requires that to reach ovr_oob and trap (the
// lowered scalar path does not check bounds — it relies on the host
// fault — so only the override build runs that probe).
const asmOverrideDriver = `package main

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"

	"ovrtest/pkg"
)

func main() {
	m := pkg.New()
	mem := m.Memory()
	for i := 0; i < 1000; i++ {
		binary.LittleEndian.PutUint32(mem[64+4*i:], math.Float32bits(float32(i)*0.25-3))
	}
	for _, c := range [][2]int32{{64, 0}, {64, 1}, {64, 7}, {68, 100}, {64, 1000}, {64, -5}} {
		fmt.Println(m.Sumf(c[0], c[1]))
	}
	if len(os.Args) > 1 && os.Args[1] == "oob" {
		func() {
			defer func() {
				if r := recover(); r != nil {
					fmt.Println("trap")
				}
			}()
			fmt.Println(m.Sumf(int32(len(mem))-8, 4))
		}()
	}
}
`

// A function that the Go compiler would inline runs its override where another
// function of the module calls it, too. The override gives another result here.
func TestAsmOverrideOfASmallFunction(t *testing.T) {
	t.Parallel()
	bin := testfixture.WasmOf(t, `(module
  (memory 1)
  (func $next (export "next") (param $x i32) (result i32) (i32.add (local.get $x) (i32.const 1)))
  (func (export "twice") (param $x i32) (result i32) (i32.mul (call $next (local.get $x)) (i32.const 2))))`)
	dir := t.TempDir()
	for name, text := range map[string]string{
		"next_arm64.s": "\tMOVWU\tl0+8(FP), R1\n\tADDW\t$100, R1, R1\n\tMOVW\tR1, r0+16(FP)\n\tRET\n",
		"next_amd64.s": "\tMOVL\tl0+8(FP), SI\n\tADDL\t$100, SI\n\tMOVL\tSI, r0+16(FP)\n\tRET\n",
		"overrides.json": `{"version": 1, "memory64": false, "functions": [{
  "export": "next", "params": ["i32"], "result": "i32",
  "bodies": [
    {"arch": "arm64", "feature": "neon", "frame": 0, "file": "next_arm64.s"},
    {"arch": "amd64", "feature": "sse4", "frame": 0, "file": "next_amd64.s"}]}]}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prog := buildMem64Bin(t, bin, `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
	fmt.Println(m.Next(5), m.Twice(5))
}
`, transpile.Options{AsmOverrides: filepath.Join(dir, "overrides.json")})
	if got := runMem64(t, prog); got != "105 210" {
		t.Errorf("got %s, want 105 210", got)
	}
}

// TestAsmOverrideEndToEnd transpiles the module twice — lowered, and
// with the project-supplied bodies — builds both, and requires the
// same outputs, including the out-of-bounds trap.
func TestAsmOverrideEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("wat2wasm"); err != nil {
		t.Skip("wat2wasm not installed")
	}
	dir := t.TempDir()
	write := func(rel string, data string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("t.wat", asmOverrideWat)
	write("overrides/sumf_arm64_neon.s", asmOverrideNeon)
	write("overrides/sumf_amd64_sse4.s", asmOverrideSSE4)
	write("overrides/overrides.json", asmOverrideManifest)
	if out, err := exec.Command("wat2wasm", "--output="+filepath.Join(dir, "t.wasm"), filepath.Join(dir, "t.wat")).CombinedOutput(); err != nil {
		t.Fatalf("wat2wasm: %v\n%s", err, out)
	}
	bin, err := os.ReadFile(filepath.Join(dir, "t.wasm"))
	if err != nil {
		t.Fatal(err)
	}

	// The program is of one package, or for packageBytes 0 of several.
	run := func(name, manifest string, packageBytes int, args ...string) (string, string) {
		t.Helper()
		m, err := transpile.Parse(bytes.NewReader(bin))
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		var buf bytes.Buffer
		res, err := transpile.Translate(&buf, m, codegen.WithMultiPackageThreshold(transpile.Options{
			Package:          "pkg",
			OutputImportPath: "ovrtest/pkg",
			AsmOverrides:     manifest,
		}, packageBytes))
		if err != nil {
			t.Fatalf("%s: Translate: %v", name, err)
		}
		mod := filepath.Join(dir, name)
		w := func(rel string, data []byte) {
			p := filepath.Join(mod, rel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		w("go.mod", []byte("module ovrtest\n\ngo 1.25.0\n"))
		driver := asmOverrideDriver
		if buf.Len() > 0 {
			w("pkg/gen.go", buf.Bytes())
		} else { // the exports are functions
			driver = strings.NewReplacer("m.Memory()", "pkg.Memory(m)", "m.Sumf(", "pkg.Sumf(m, ").Replace(driver)
		}
		var asm strings.Builder
		for rel, data := range res.Files {
			w("pkg/"+rel, data)
			if strings.HasSuffix(rel, ".h") {
				asm.Write(data)
			}
		}
		for n, data := range res.Sidecars {
			w("pkg/"+n, data)
		}
		w("main.go", []byte(driver))
		outs := goRunAtCPULevels(t, mod, args...)
		for level, out := range outs {
			if out != outs["host"] {
				t.Errorf("%s, %s: got\n%s\nthe host's CPU level gives\n%s", name, level, out, outs["host"])
			}
		}
		return outs["host"], asm.String()
	}
	manifest := filepath.Join(dir, "overrides", "overrides.json")
	plain, plainAsm := run("plain", "", -1)
	over, overAsm := run("override", manifest, -1, "oob")
	several, severalAsm := run("several", manifest, 0, "oob")
	if several != over {
		t.Fatalf("output of several packages gives\n%s\nthat of one\n%s", several, over)
	}
	overLines := strings.Split(strings.TrimSpace(over), "\n")
	if len(overLines) != 7 || overLines[6] != "trap" {
		t.Fatalf("override build: expected six sums and a trap:\n%s", over)
	}
	if want := strings.Join(overLines[:6], "\n") + "\n"; plain != want {
		t.Fatalf("outputs differ\nlowered:\n%s\noverride:\n%s", plain, want)
	}
	if overLines[0] != "0" || overLines[2] != "-15.75" {
		t.Fatalf("unexpected sums:\n%s", over)
	}
	feature := map[string]string{"arm64": "ovrneon", "amd64": "ovrsse4"}[runtime.GOARCH]
	for _, asm := range []string{overAsm, severalAsm} {
		if !strings.Contains(asm, feature) || !strings.Contains(asm, "ovr_oob:") {
			t.Fatalf("override body not emitted for %s", runtime.GOARCH)
		}
	}
	if !strings.Contains(severalAsm, "\tovrtest∕pkg∕base·Wasm_trap_simd_oob(SB)") {
		t.Fatal("the override body does not call the trap of base by its name")
	}
	if strings.Contains(plainAsm, "ovr_oob:") {
		t.Fatal("lowered build must not carry override bodies")
	}
}
