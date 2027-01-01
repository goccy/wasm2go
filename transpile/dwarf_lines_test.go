package transpile_test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
	"github.com/goccy/wasm2go/transpile"
)

// withDWARF returns the wasm module bin with debugging information that puts
// the instruction n (from 1) of the function f (from 0) on line
// base+100*(f+1)+n of /src/guest.c, in column 7. Like a linker, it also leaves the lines of a
// function that is not in the module, at the address wasm-ld gives such.
func withDWARF(t *testing.T, bin []byte, base uint64) []byte {
	t.Helper()
	m, err := wasm.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	le := binary.LittleEndian
	uleb := func(b []byte, v uint64) []byte { return binary.AppendUvarint(b, v) }

	// The line number program: a sequence for each function.
	var prog []byte
	line := uint64(1)
	for f, fn := range m.Functions {
		row := func(offset int, want uint64) {
			prog = append(prog, 0, 5, 2) // DW_LNE_set_address
			prog = le.AppendUint32(prog, fn.Offset+uint32(offset))
			prog = append(prog, 9) // DW_LNS_fixed_advance_pc, by nothing
			prog = le.AppendUint16(prog, 0)
			prog = append(prog, 3) // DW_LNS_advance_line
			for d := int64(want) - int64(line); ; {
				c := byte(d & 0x7f)
				d >>= 7
				if d == 0 && c&0x40 == 0 || d == -1 && c&0x40 != 0 {
					prog = append(prog, c)
					break
				}
				prog = append(prog, c|0x80)
			}
			line = want
			prog = append(prog, 5, 7, 1) // DW_LNS_set_column, DW_LNS_copy
		}
		r := wasm.NewInstrReader(fn.Body)
		decls, err := r.ReadU32()
		if err != nil {
			t.Fatal(err)
		}
		for range decls { // a count and a type
			if _, err := r.ReadU32(); err != nil {
				t.Fatal(err)
			}
			if _, err := r.ReadByte(); err != nil {
				t.Fatal(err)
			}
		}
		for n := uint64(1); !r.EOF(); n++ {
			row(r.Pos(), base+100*uint64(f+1)+n)
			op, err := r.ReadByte()
			if err != nil {
				t.Fatal(err)
			}
			if err := r.SkipImmediates(op); err != nil {
				t.Fatal(err)
			}
		}
		prog = append(prog, 0, 1, 1) // DW_LNE_end_sequence
		line = 1
	}
	if len(m.Functions) > 0 {
		// The sequence of a function the linker dropped.
		prog = append(prog, 0, 5, 2, 0xff, 0xff, 0xff, 0xff) // DW_LNE_set_address
		for range 60 {
			prog = append(prog, 3, 1, 9) // DW_LNS_advance_line, DW_LNS_fixed_advance_pc
			prog = append(le.AppendUint16(prog, 8), 1)
		}
		prog = append(prog, 0, 1, 1)
	}

	header := []byte{1, 1, 1, 0xfb, 14, 13} // instruction lengths, default_is_stmt, line_base -5, line_range, opcode_base
	header = append(header, 0, 1, 1, 1, 1, 0, 0, 0, 1, 0, 0, 1)
	header = append(header, 0) // no directories
	header = append(header, "guest.c\x00\x00\x00\x00"...)
	header = append(header, 0) // no more files
	lines := le.AppendUint16(nil, 4)
	lines = le.AppendUint32(lines, uint32(len(header)))
	lines = append(append(lines, header...), prog...)
	lines = append(le.AppendUint32(nil, uint32(len(lines))), lines...)

	// One compile unit: DW_AT_name, DW_AT_comp_dir, DW_AT_stmt_list.
	abbrev := []byte{1, 0x11, 0, 0x03, 0x08, 0x1b, 0x08, 0x10, 0x17, 0, 0, 0}
	info := le.AppendUint16(nil, 4)
	info = append(le.AppendUint32(info, 0), 4, 1)
	info = append(info, "guest.c\x00/src\x00"...)
	info = le.AppendUint32(info, 0)
	info = append(le.AppendUint32(nil, uint32(len(info))), info...)

	out := bytes.Clone(bin)
	for _, s := range []struct {
		name string
		data []byte
	}{{".debug_abbrev", abbrev}, {".debug_info", info}, {".debug_line", lines}} {
		payload := append(append(uleb(nil, uint64(len(s.name))), s.name...), s.data...)
		out = append(uleb(append(out, 0), uint64(len(payload))), payload...)
	}
	return out
}

// TestDWARFLines translates a module with debugging information with
// Options.DWARFLines: the trace of a trap names the line of the instruction
// that trapped, in the source, and what is no instruction of the module keeps
// its line in the generated file.
func TestDWARFLines(t *testing.T) {
	bin := withDWARF(t, testfixture.Wasm(t, "arith"), 0)
	const divS = 3 // the function's index, whose third instruction divides
	for _, tc := range []struct {
		name      string
		threshold int
	}{{"single", 1 << 30}, {"several packages", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			defer transpile.SetMultiPackageThreshold(tc.threshold)()
			call := "m.DivS(1, 0)"
			if tc.threshold == 0 {
				call = "pkg.DivS(m, 1, 0)"
			}
			dir := buildMem64Bin(t, bin, `package main

import (
	"fmt"
	"runtime"
	"strings"

	"m64test/pkg"
)

func main() {
	defer func() {
		recover()
		pcs := make([]uintptr, 32)
		frames := runtime.CallersFrames(pcs[:runtime.Callers(0, pcs)])
		for {
			f, more := frames.Next()
			if strings.HasSuffix(strings.ToLower(f.Function), ".fn`+fmt.Sprint(divS)+`") {
				fmt.Println(f.File, f.Line)
			}
			if !more {
				return
			}
		}
	}()
	m := pkg.New()
	`+call+`
}
`, transpile.Options{DWARFLines: true})
			if got, want := runMem64(t, dir), fmt.Sprintf("/src/guest.c %d", 100*(divS+1)+3); got != want {
				t.Errorf("the trap is at %q, want %q", got, want)
			}
			for _, name := range generatedFiles(t, dir) {
				declLinesAreTheFiles(t, name, "m64test"+filepath.ToSlash(strings.TrimPrefix(name, dir)))
			}
		})
	}
}

// generatedFiles returns the Go files of the package pkg in dir, and of those
// below it.
func generatedFiles(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "pkg", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	more, err := filepath.Glob(filepath.Join(dir, "pkg", "*", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	return append(files, more...)
}

// guestLinesAreGiven fails the test if a statement of the Go file is on a line
// of the guest's source only because it comes after one that is there.
func guestLinesAreGiven(t *testing.T, name string) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	given := map[int]bool{} // lines of the file with a directive for their first statement
	for _, group := range f.Comments {
		for _, c := range group.List {
			line := fset.PositionFor(c.Pos(), false).Line
			if strings.HasPrefix(c.Text, "//line ") {
				given[line+1] = true
			} else if strings.HasPrefix(c.Text, "/*line ") {
				given[line] = true
			}
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.BlockStmt, *ast.DeclStmt, *ast.EmptyStmt:
		case ast.Stmt:
			if at := fset.PositionFor(s.Pos(), false); filepath.Base(fset.Position(s.Pos()).Filename) == "guest.c" && !given[at.Line] {
				t.Errorf("the statement at %v is said to be at %v by none of its own", at, fset.Position(s.Pos()))
			}
		}
		return true
	})
}

// declLinesAreTheFiles fails the test unless every declaration of the Go file
// begins where the file has it, whatever the line directives, which name the
// file as the Go toolchain does with -trimpath. So it is when gofmt has
// formatted the file.
func declLinesAreTheFiles(t *testing.T, name, trimmed string) {
	t.Helper()
	src, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	formatted, err := format.Source(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range [][]byte{src, formatted} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, src, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			pos := d.Pos()
			if fn, ok := d.(*ast.FuncDecl); ok {
				pos = fn.Type.Pos() // without its comment
			}
			if got, want := fset.PositionFor(pos, true), fset.PositionFor(pos, false); got.Line != want.Line || got.Filename != want.Filename && got.Filename != filepath.Join(filepath.Dir(name), trimmed) {
				t.Errorf("the declaration at %v is said to be at %v", want, got)
			}
		}
	}
}

// Without debugging information there are no lines to give.
func TestDWARFLinesNeedDWARF(t *testing.T) {
	for name, bin := range map[string][]byte{
		"no DWARF": testfixture.Wasm(t, "arith"),
		"no line":  withDWARF(t, []byte("\x00asm\x01\x00\x00\x00"), 0),
	} {
		_, err := transpile.Transpile(bytes.NewReader(bin), io.Discard, transpile.Options{Package: "pkg", OutputImportPath: "example.com/pkg", DWARFLines: true})
		if err == nil || !strings.Contains(err.Error(), "DWARFLines: the module ") {
			t.Errorf("%s: %v", name, err)
		}
	}
	m, err := transpile.Parse(bytes.NewReader(withDWARF(t, testfixture.Wasm(t, "arith"), 0)))
	if err != nil {
		t.Fatal(err)
	}
	if m.DWARF != nil {
		t.Error("Parse keeps the debugging information")
	}
	_, err = transpile.Translate(io.Discard, m, transpile.Options{Package: "pkg", OutputImportPath: "example.com/pkg", DWARFLines: true})
	if err == nil || !strings.Contains(err.Error(), "ParseDWARF") {
		t.Errorf("read without debugging information: %v", err)
	}
}

// The main package of several may have a function of the name of a wasm
// function: that of an export called fn0. It is on no line of the source.
func TestDWARFLinesOfExportNamedLikeFunction(t *testing.T) {
	defer transpile.SetMultiPackageThreshold(1)()
	bin := withDWARF(t, testfixture.WasmOf(t, `(module (memory 1)
  (func (param i32) (i32.store (local.get 0) (i32.const 1)) (i32.store (local.get 0) (i32.const 2)))
  (func (export "fn0") (param i32) (call 0 (local.get 0)) (call 0 (i32.const 8))))`), 0)
	var main bytes.Buffer
	res, err := transpile.Transpile(bytes.NewReader(bin), &main, transpile.Options{Package: "pkg", OutputImportPath: "example.com/pkg", DWARFLines: true})
	if err != nil {
		t.Fatal(err)
	}
	res.Files["main.go"] = append(res.Files["main.go"], main.Bytes()...)
	wrapper, inChunk := false, false
	for name, src := range res.Files {
		if filepath.Dir(name) != "." {
			inChunk = inChunk || bytes.Contains(src, []byte("/*line /src/guest.c:103:")) // the first store
			continue
		}
		wrapper = wrapper || bytes.Contains(src, []byte("func Fn0("))
		if bytes.Contains(src, []byte("/*line ")) {
			t.Errorf("%s, of the main package, has source lines", name)
		}
	}
	if !wrapper || !inChunk {
		t.Errorf("the export's function is there: %v, the function's lines are: %v", wrapper, inChunk)
	}
}

// The assignment of a branch's result is on the line of the instruction that
// computes it, which may have no statement of its own.
func TestDWARFLinesOfBranchResults(t *testing.T) {
	bin := withDWARF(t, testfixture.WasmOf(t, `(module (global (mut i32) (i32.const 0))
  (func (export "f") (param i32 i32) (result i32)
    local.get 0
    if (result i32)
      local.get 1
      i32.const 3
      i32.mul                                     ;; 105
    else
      local.get 1
      global.set 0                                ;; 108
      local.get 1
      i32.const 5
      i32.mul                                     ;; 111
    end)
  (func (export "g") (param i32) (result i32)
    block
      block
        loop ;; with two exits, so in the goto form
          local.get 0
          br_if 2
          local.get 0
          i32.const 7
          i32.mul                                 ;; 208
          local.set 0
          global.get 0                            ;; 210
          br_table 1 1 0
        end
      end
      i32.const 77
      return
    end
    local.get 0))`), 0)
	res, err := transpile.Transpile(bytes.NewReader(bin), io.Discard, transpile.Options{Package: "pkg", OutputImportPath: "example.com/pkg", DWARFLines: true})
	if err != nil {
		t.Fatal(err)
	}
	src := res.Files["pkg_pure.go"]
	for _, want := range []string{":105:7*/a = l1 * 3", ":108:7*/m.g0 = l1", ":111:7*/a = l1 * 5", ":208:7*/a = a * 7", ":210:7*/switch"} {
		if !bytes.Contains(src, []byte(want)) {
			t.Errorf("no %q in\n%s", want, src)
		}
	}
}

// The trace of a trap has the lines of the instructions that ran, also where
// the statement that traps, or calls, is for no value: unreachable, a loop
// made a function of its own, a spent step budget. It has them where the
// translation could merge accesses, or test several at once.
func TestDWARFLinesOfTraps(t *testing.T) {
	t.Parallel()
	bin := withDWARF(t, testfixture.WasmOf(t, `(module (memory i64 1 4) (global (mut i32) (i32.const 0))
  (func (export "loop") (param i32 i32 i32) (result i32) (local i32)
    local.get 0
    i32.const 77
    i32.eq
    if
      unreachable                                 ;; 105
    end
    loop                                          ;; 107
      local.get 3
      i32.const 100
      local.get 1
      i32.div_u                                   ;; 111
      i32.add
      local.set 3
      local.get 0
      i32.const 1
      i32.shr_u
      local.tee 0
      br_if 0
    end
    local.get 3
    local.get 2
    i32.div_s)                                    ;; 122
  (func (export "sum") (param i64 i32) (result i32) (local i32)
    local.get 1
    i32.const 77
    i32.eq
    if
      unreachable
    end
    loop                                          ;; 207
      local.get 2
      local.get 0
      i32.load                                    ;; 210
      i32.add
      local.set 2
      local.get 0
      i64.const 4
      i64.add
      local.set 0
      local.get 1
      i32.const 1
      i32.sub
      local.tee 1
      br_if 0
    end
    local.get 2)
  (func (export "simd") (param i64 i64 i64)
    local.get 0
    local.get 1
    v128.load                                     ;; 303
    local.get 2
    v128.load                                     ;; 305
    i32x4.add
    v128.store)                                   ;; 307
  (func (export "group") (param i64) (result i32)
    local.get 0
    v128.load offset=65488                        ;; 402
    local.get 0
    v128.load offset=65504                        ;; 404
    i32x4.add
    local.get 0
    v128.load offset=65520                        ;; 407
    i32x4.add
    i32x4.extract_lane 0)
  (func (export "spin") (param i32)
    local.get 0
    global.set 0
    loop                                          ;; 503
      br 0
    end)
  (func (export "branch") (param i32) (result i32)
    local.get 0
    global.set 0
    loop                                          ;; 603
      local.get 0
      if
        global.get 0
        i32.const 1
        i32.sub
        global.set 0
      else
        i32.const 0
        global.set 0
      end
      i64.const 4
      i32.const 100
      global.get 0
      i32.div_u                                   ;; 617
      i32.store
      global.get 0
      br_if 0
    end
    i32.const 1)
  (func (export "unrolled") (param i64 i32) (result i32) (local v128)
    loop
      local.get 2
      local.get 0
      v128.load                                   ;; 704
      local.get 0
      v128.load offset=16                         ;; 706
      i32x4.mul
      i32x4.add
      local.set 2
      local.get 0
      i64.const 32
      i64.add
      local.set 0
      local.get 1
      i32.const 1
      i32.sub
      local.tee 1
      br_if 0
    end
    local.get 2
    i32x4.extract_lane 0)
  (func (export "order") (param i64 i32) (result i32) (local i32)
    loop
      local.get 2
      local.get 0
      i64.const 8
      i64.xor
      i32.load                                    ;; 806
      i32.add
      local.get 0
      i32.load                                    ;; 809
      i32.add
      local.set 2
      local.get 0
      i64.const 4
      i64.add
      local.set 0
      local.get 1
      i32.const 1
      i32.sub
      local.tee 1
      br_if 0
    end
    local.get 2)
  ;; Two of the three ways of the br_table meet before all do: Go code with
  ;; labels, and no for statement.
  (func (export "joined") (param i32)
    loop                                          ;; 901
      block
        block
          block
            block
              local.get 0
              br_table 0 1 3
            end
            i32.const 1
            global.set 0
            br 1
          end
          i32.const 2
          global.set 0
        end
        global.get 0
        i32.const 3
        i32.add
        global.set 0
      end
      br 0
    end)
  (func $tail (export "tail") (param i32 i32) (result i32)
    i32.const 100                                 ;; 1001
    local.get 1
    i32.div_u                                     ;; 1003
    i32.const 1
    i32.eq
    if
      i32.const 1
      return
    end
    local.get 0
    i32.const 3
    i32.mul
    local.get 1
    i32.const 1
    i32.sub
    return_call $tail)
  (func $deep (export "deep") (param i32) (result i32)
    local.get 0                                   ;; 1101
    i32.const 1
    i32.add
    call $deep                                    ;; 1104
    i32.const 1
    i32.add)
  (func (export "calling") (param i32) (result i32)
    loop                                          ;; 1201
      local.get 0
      i32.const 100
      local.get 0
      i32.div_u
      call $deep                                  ;; 1206
      i32.add
      local.tee 0
      br_if 0
    end
    local.get 0)
  (func (export "half") (param i64 i64) (local v128 f32 i32 i32 i32)
    local.get 1
    v128.load
    local.set 2
`+halfStore(0)+halfStore(1)+halfStore(2)+halfStore(3)+`))
`), 0)
	secondHalf := 1303 + 2*strings.Count(halfStore(0), "\n")
	calls := `
	trace(func() { m.Loop(77, 1, 1) })
	trace(func() { m.Loop(3, 0, 1) })
	trace(func() { m.Loop(3, 1, 0) })
	trace(func() { m.Sum(0x7ffff0000, 3) })
	trace(func() { m.Simd(0, 1<<40, 0) })
	trace(func() { m.Simd(0, 0, 1<<40) })
	trace(func() { m.Simd(1<<40, 0, 0) })
	trace(func() { m.Group(17) })
	trace(func() { m.Group(1) })
	trace(func() { m.Branch(3) })
	trace(func() { m.Unrolled(65536-16-5*32, 12) })
	trace(func() { m.Order(1<<40, 3) })
	trace(func() { m.Tail(1, 40) })
	trace(func() { m.Half(65536-2, 0) })
`
	for _, tc := range []struct {
		name, calls, want string
		opts              transpile.Options
	}{
		{"plain", calls, fmt.Sprint("105 / 111 / 122 / 210 / 303 / 305 / 307 / 404 / 407 / 617 / 706 / 806 / 1003 / ", secondHalf, " /"),
			transpile.Options{SIMDUnroll: 4}},
		{"loops are functions", calls, fmt.Sprint("105 / 111 107 / 122 / 210 207 / 303 / 305 / 307 / 404 / 407 / 617 603 / 706 / 806 801 / 1003 1001 / ", secondHalf, " /"),
			transpile.Options{OutlineMinValues: 5}},
		{"steps", `
	m.SetStepLimit(5)
	trace(func() { m.Loop(-1, 1, 1) })
	m.SetStepLimit(5)
	trace(func() { m.Spin(1) })
	m.SetStepLimit(5)
	trace(func() { m.Joined(1) })
	m.SetStepLimit(5)
	trace(func() { m.Tail(1, 1000) })
	m.SetStepLimit(1)
	trace(func() { m.Deep(1) })
`, "107 / 503 / 901 / 1001 / 1101 1104 1104 /", transpile.Options{StepBudget: true}},
		{"steps of loops that are functions", `
	m.SetStepLimit(5)
	trace(func() { m.Tail(1, 1000) })
	m.SetStepLimit(2)
	m.Loop(1, 1, 1) // takes both
	trace(func() { m.Calling(1) })
`, "1001 1001 / 1201 1201 /", transpile.Options{StepBudget: true, OutlineMinValues: 5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.opts.DWARFLines = true
			dir := buildMem64Bin(t, bin, `package main

import (
	"fmt"
	"path/filepath"
	"runtime"

	"m64test/pkg"
)

// trace prints the lines of the guest's source in the trace of the trap of f.
func trace(f func()) {
	defer func() {
		recover()
		pcs := make([]uintptr, 32)
		frames := runtime.CallersFrames(pcs[:runtime.Callers(0, pcs)])
		for more := true; more; {
			var f runtime.Frame
			if f, more = frames.Next(); filepath.Base(f.File) == "guest.c" {
				fmt.Print(f.Line, " ")
			}
		}
		fmt.Print("/ ")
	}()
	f()
}

func main() {
	m := pkg.New()`+tc.calls+`}
`, tc.opts)
			if got := runMem64(t, dir); got != tc.want {
				t.Errorf("the traps are at %s want %s", got, tc.want)
			}
			for _, name := range generatedFiles(t, dir) {
				guestLinesAreGiven(t, name)
			}
		})
	}
}

// halfStore returns the instructions that store the lane of the vector in
// local 2 as a half float at that place of the array at local 0, as a C
// compiler has them. The translation makes one store of those of four lanes.
func halfStore(lane int) string {
	return fmt.Sprintf(`    local.get 0
    i32.const 0x7E00
    local.get 2
    f32x4.extract_lane %d
    local.tee 3
    f32.abs
    f32.const 0x1p+112
    f32.mul
    f32.const 0x1p-110
    f32.mul
    local.get 3
    i32.reinterpret_f32
    local.tee 4
    i32.const 1
    i32.shl
    local.tee 5
    i32.const 0x71000000
    local.get 5
    i32.const 0x71000000
    i32.gt_u
    select
    i32.const 1
    i32.shr_u
    i32.const 0x7F800000
    i32.and
    i32.const 0x07800000
    i32.add
    f32.reinterpret_i32
    f32.add
    i32.reinterpret_f32
    local.tee 6
    i32.const 13
    i32.shr_u
    i32.const 0x7C00
    i32.and
    local.get 6
    i32.const 0xFFF
    i32.and
    i32.add
    local.get 5
    i32.const 0xFF000000
    i32.gt_u
    select
    local.get 4
    i32.const 16
    i32.shr_u
    i32.const 0x8000
    i32.and
    i32.or
    i32.store16 offset=%d
`, lane, 2*lane)
}

// The options that merge or reorder memory accesses have no effect on output
// that has lines: a trap is on the line of one access.
func TestDWARFLinesKeepAccessesApart(t *testing.T) {
	for _, tc := range []struct {
		module []byte
		opts   transpile.Options
	}{
		{testfixture.Wasm(t, "simd_m64_word_gather_high.wasm"), transpile.Options{F16Table: true}},
		{testfixture.Wasm(t, "cg_simd_loop.wasm"), transpile.Options{SIMDUnroll: 4}},
		{testfixture.Wasm(t, "cg_simd_loop.wasm"), transpile.Options{FuseLoops: true, FuseLoopUnroll: 4}},
	} {
		bin := withDWARF(t, tc.module, 0)
		translate := func(opts transpile.Options, lines bool) map[string][]byte {
			opts.Package, opts.OutputImportPath, opts.PureOnly, opts.DWARFLines = "pkg", "example.com/pkg", true, lines
			var out bytes.Buffer
			res, err := transpile.Transpile(bytes.NewReader(bin), &out, opts)
			if err != nil {
				t.Fatal(err)
			}
			files := maps.Clone(res.Files)
			files["pkg.go"] = out.Bytes()
			return files
		}
		same := func(lines bool) bool {
			return maps.EqualFunc(translate(tc.opts, lines), translate(transpile.Options{}, lines), bytes.Equal)
		}
		if same(false) {
			t.Errorf("%+v has no effect without lines either", tc.opts)
		}
		if !same(true) {
			t.Errorf("%+v has an effect", tc.opts)
		}
	}
}

// A line that Go has no directive for is left out.
func TestDWARFLinesGoCannotExpress(t *testing.T) {
	bin := testfixture.Wasm(t, "arith")
	translate := func(bin []byte) string {
		var out strings.Builder
		res, err := transpile.Transpile(bytes.NewReader(bin), &out, transpile.Options{Package: "pkg", OutputImportPath: "example.com/pkg", DWARFLines: true})
		if err != nil {
			t.Fatal(err)
		}
		for _, src := range res.Files {
			out.Write(src)
		}
		return out.String()
	}
	if !strings.Contains(translate(withDWARF(t, bin, 1<<30-10000)), "/*line ") {
		t.Error("no line below the limit")
	}
	if strings.Contains(translate(withDWARF(t, bin, 1<<30)), "/*line ") {
		t.Error("a line above the limit")
	}
	for _, name := range []string{"caf\xe9\xe9.c", "a*/b*/c", "a\nb\nc.c", "a\rb\rc.c", "\ufeffab.c"} {
		named := bytes.ReplaceAll(withDWARF(t, bin, 0), []byte("guest.c"), []byte(name))
		if strings.Contains(translate(named), "/*line ") {
			t.Errorf("a line of the file %q", name)
		}
	}
}
