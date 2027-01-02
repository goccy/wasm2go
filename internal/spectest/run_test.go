package spectest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/build"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/goccy/wasm2go/internal/gcasm"
	"github.com/goccy/wasm2go/internal/wasm"
	"github.com/goccy/wasm2go/transpile"
)

// commandsRun is how many commands TestCommands runs. The others need a module
// that is not translated (see knownModules), or are of a kind that is left out.
const commandsRun = 59008

// commandsRunBigEndian is commandsRun for a big-endian CPU, without the modules
// that errByteOrder is about.
const commandsRunBigEndian = 58027

// errByteOrder is the error for a module that does not run right on a big-endian
// CPU yet.
var errByteOrder = errors.New("vectors or atomic values are not read and written in little-endian order")

// TestCommands runs the commands of the scripts on the translated modules, for
// the platform that GOOS and GOARCH name when the test runs (see
// `make test-spec-big-endian`): translated to Go only, and to assembly if there
// is one for the platform.
func TestCommands(t *testing.T) {
	scripts := loadSuite(t)
	t.Run("Go", func(t *testing.T) { runCommands(t, scripts, true) })
	t.Run("assembly", func(t *testing.T) {
		arch := build.Default.GOARCH
		if arch != "amd64" && arch != "arm64" {
			t.Skip("there is no assembly for " + arch)
		}
		defer gcasm.SetArchs(arch)()
		runCommands(t, scripts, false)
	})
}

// runCommands runs the commands of the scripts: one program, testdata/run, has
// all modules.
func runCommands(t *testing.T, scripts []script, pure bool) {
	// Nothing uses the compiled packages again.
	t.Setenv("GOCACHE", t.TempDir())
	bigEndian, err := build.Default.MatchFile(filepath.Join(build.Default.GOROOT, "src", "encoding", "binary"), "native_endian_big.go")
	if err != nil {
		t.Fatal(err)
	}
	wantRun := commandsRun
	if bigEndian {
		wantRun = commandsRunBigEndian
	}
	dir := t.TempDir()
	type translation struct {
		pkg string
		err error
	}
	type use struct {
		script, file string
		line         int
		mod          *translation
	}
	var uses []use
	t.Run("translate", func(t *testing.T) {
		translations := map[string]*translation{} // by the contents of the modules, which scripts share
		for _, s := range scripts {
			for _, c := range s.Commands {
				name := c.wasmFile()
				switch c.Type {
				case "assert_malformed", "assert_invalid", "assert_unlinkable":
					name = ""
				}
				if name == "" {
					continue
				}
				bin, err := os.ReadFile(filepath.Join(s.dir, name))
				if err != nil {
					t.Fatal(err)
				}
				mod, ok := translations[string(bin)]
				if !ok {
					mod = &translation{pkg: fmt.Sprintf("m%d", len(translations))}
					translations[string(bin)] = mod
					t.Run(mod.pkg, func(t *testing.T) {
						t.Parallel()
						if bigEndian && hasVectorOrAtomicAccess(t, bin) {
							mod.err = errByteOrder
						} else {
							mod.err = translate(t, bin, filepath.Join(dir, mod.pkg), mod.pkg, pure)
						}
					})
				}
				uses = append(uses, use{s.name, name, c.Line, mod})
			}
		}
	})
	var table strings.Builder
	imports := map[string]bool{}
	refused := knownModules.byScript()
	for _, u := range uses {
		if u.mod.err == nil {
			imports[fmt.Sprintf("\t%q\n", "suite/"+u.mod.pkg)] = true
			fmt.Fprintf(&table, "\t%q: %s.Instantiate,\n", u.script+"/"+u.file, u.mod.pkg)
		} else if !refused[u.script][u.line] && !errors.Is(u.mod.err, errByteOrder) {
			t.Errorf("%s, line %d: %v", u.script, u.line, u.mod.err)
		}
	}
	// (module (memory (export "memory") 1 2))
	if err := translate(t, []byte("\x00asm\x01\x00\x00\x00\x05\x04\x01\x01\x01\x02\x07\x0a\x01\x06memory\x02\x00"), filepath.Join(dir, "host"), "host", pure); err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile("testdata/run/main.go")
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"go.mod":  []byte("module suite\n\ngo 1.25\n"),
		"main.go": program,
		"modules.go": fmt.Appendf(nil, "package main\n\nimport (\n%s)\n\nvar modules = map[string]instantiate{\n%s}\n",
			strings.Join(slices.Sorted(maps.Keys(imports)), ""), &table),
	} {
		writeFile(t, filepath.Join(dir, name), data)
	}
	build := exec.Command("go", "build", "-o", "run", ".")
	build.Dir = dir
	if msg, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, msg)
	}
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok { // stderr tells which script does not end
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-10*time.Second))
		defer cancel()
	}
	var stderr bytes.Buffer
	run := exec.CommandContext(ctx, filepath.Join(dir, "run"), filepath.Dir(filepath.Dir(filepath.Clean(scripts[0].dir))))
	run.Stderr = &stderr
	stdout, runErr := run.Output()
	known := knownFailures.byScript()
	for dec := json.NewDecoder(bytes.NewReader(stdout)); ; {
		var o struct {
			Script string
			Line   int
			Msg    string
			Ran    int
		}
		if err := dec.Decode(&o); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if o.Script == "" {
			if o.Ran != wantRun {
				t.Errorf("%d commands ran, not %d", o.Ran, wantRun)
			}
			continue
		}
		if !known[o.Script][o.Line] {
			t.Errorf("%s, line %d: %s", o.Script, o.Line, o.Msg)
		}
		delete(known[o.Script], o.Line)
	}
	if runErr != nil { // an overflow of the stack ends the program
		t.Fatalf("%v\n%s", runErr, &stderr)
	}
	for script, lines := range known {
		if len(lines) > 0 {
			t.Errorf("knownFailures has lines of %s that do not fail or did not run: %v", script, lines)
		}
	}
}

func writeFile(t *testing.T, name string, data []byte) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o700), os.WriteFile(name, data, 0o600)); err != nil {
		t.Fatal(err)
	}
}

// hasVectorOrAtomicAccess reports whether the module has an instruction that
// reads or writes the memory as a vector or atomically.
func hasVectorOrAtomicAccess(t *testing.T, bin []byte) bool {
	t.Helper()
	m, err := transpile.Parse(bytes.NewReader(bin))
	if err != nil {
		return false // translate returns the error
	}
	for _, f := range m.Functions {
		r := wasm.NewInstrReader(f.Body)
		locals, err := r.ReadU32()
		for range locals {
			_, countErr := r.ReadU32()
			_, typeErr := r.ReadValType()
			err = errors.Join(err, countErr, typeErr)
		}
		for err == nil && !r.EOF() {
			var op byte
			if op, err = r.ReadByte(); err != nil {
				break
			}
			if op == wasm.OpPrefixFD || op == wasm.OpPrefixFE {
				sub, err := wasm.NewInstrReader(r.Src()[r.Pos():]).ReadU32()
				if err != nil {
					t.Fatal(err)
				}
				if op == wasm.OpPrefixFE && sub != 0x03 || // all but atomic.fence
					op == wasm.OpPrefixFD && (sub <= 0x0b || 0x54 <= sub && sub <= 0x5d) {
					return true
				}
			}
			err = r.SkipImmediates(op)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return false
}

// translate writes the package pkg for the module to dir, with a function
// Instantiate of the type instantiate in testdata/run. It returns the error of
// the translator.
func translate(t *testing.T, bin []byte, dir, pkg string, pure bool) error {
	t.Helper()
	m, err := transpile.Parse(bytes.NewReader(bin))
	if err != nil {
		return err
	}
	// The package gets names that instantiateSource knows.
	src := instantiateSource(pkg, m)
	for i := range m.Imports {
		m.Imports[i].Module, m.Imports[i].Name = "host", fmt.Sprintf("I%d", i)
	}
	entries := []string{}
	for i := range m.Exports {
		m.Exports[i].Name = fmt.Sprintf("E%d", i)
		if e := m.Exports[i]; e.Kind != wasm.ExportGlobal || e.Index >= m.NumImportedGlobals {
			entries = append(entries, e.Name)
		}
	}
	var code bytes.Buffer
	res, err := transpile.Translate(&code, m, transpile.Options{
		Package: pkg, PureOnly: pure, OutputImportPath: "suite/" + pkg, EntryExports: entries,
		// A 64-bit memory of another module may have a lower limit than m wants.
		Memory64InstanceLimit: m.NumImportedMems > 0,
	})
	if err != nil {
		return err
	}
	writeFile(t, filepath.Join(dir, "module.go"), code.Bytes())
	writeFile(t, filepath.Join(dir, "instantiate.go"), []byte(src))
	for _, files := range []map[string][]byte{res.Files, res.AuxFiles, res.Sidecars} {
		for name, data := range files {
			writeFile(t, filepath.Join(dir, name), data)
		}
	}
	return nil
}

// goType returns the type of a value in translated code.
func goType(v wasm.ValType) string {
	switch v {
	case wasm.ValI32:
		return "int32"
	case wasm.ValI64:
		return "int64"
	case wasm.ValF32:
		return "float32"
	case wasm.ValF64:
		return "float64"
	case wasm.ValV128:
		return "[2]uint64"
	}
	return "any" // a reference
}

const tableType = "*struct{ Elems []any; Max uint32 }"

// instantiateSource returns a file of the translated package of m, which
// imports what I0, I1, ... name from a module host and exports E0, E1, ...
func instantiateSource(pkg string, m *wasm.Module) string {
	var fields, methods, links, exports strings.Builder
	args, constructor := "host", "New"
	var globals []string // pointers to the imported globals
	var tags []string    // the imported tags
	for i, imp := range m.Imports {
		from := fmt.Sprintf("link(%q, %q)", imp.Module, imp.Name)
		var typ, result, value string
		switch imp.Kind {
		case wasm.ImportFunc:
			ft := m.Types[imp.TypeIdx]
			var params, results, names []string
			for j, p := range ft.Params {
				names = append(names, "p"+strconv.Itoa(j))
				params = append(params, names[j]+" "+goType(p))
			}
			for _, r := range ft.Results {
				results = append(results, goType(r))
			}
			signature := fmt.Sprintf("(%s) (%s)", strings.Join(params, ", "), strings.Join(results, ", "))
			call := fmt.Sprintf("h.i%d(%s)", i, strings.Join(names, ", "))
			if len(results) > 0 {
				call = "return " + call
			}
			fmt.Fprintf(&methods, "func (h imports) I%d(_ *Module, %s { %s }\n", i, signature[1:], call)
			typ = "func" + signature
		case wasm.ImportTag:
			var operands []string
			for _, p := range m.Types[imp.Tag.TypeIdx].Params {
				operands = append(operands, goType(p))
			}
			typ = fmt.Sprintf("*func(%s)", strings.Join(operands, ", "))
			tags = append(tags, fmt.Sprintf("host.i%d", i))
		case wasm.ImportGlobal:
			typ = "*" + goType(imp.Global.Type)
			result, value = typ, fmt.Sprintf("h.i%d", i)
			if !imp.Global.Mutable {
				result, value = typ[1:], "*"+value
			}
			globals = append(globals, fmt.Sprintf("host.i%d", i))
		case wasm.ImportTable:
			typ, result, value = tableType, tableType, fmt.Sprintf("h.i%d", i)
		case wasm.ImportMemory:
			args, constructor = "host, "+from, "NewWithLinkedMemory"
			if imp.Memory.Limits.Shared {
				fmt.Fprintf(&links, "\tmemory := %s.([]byte)\n\tInstallDataSegments(memory)\n", from)
				args, constructor = "host, memory[:cap(memory)], uint64(len(memory))", "NewWithMemory"
			}
		}
		if typ != "" {
			fmt.Fprintf(&fields, "\ti%d %s\n", i, typ)
			fmt.Fprintf(&links, "\thost.i%d = %s.(%s)\n", i, from, typ)
		}
		if result != "" {
			fmt.Fprintf(&methods, "func (h imports) I%d(*Module) %s { return %s }\n", i, result, value)
		}
	}
	linkTags := ""
	if len(tags) > 0 {
		linkTags = fmt.Sprintf("\tm.LinkTags(%s)\n", strings.Join(tags, ", "))
	}
	for i, e := range m.Exports {
		var value string
		switch e.Kind {
		case wasm.ExportFunc:
			value = fmt.Sprintf("m.E%d", i)
		case wasm.ExportTable, wasm.ExportTag:
			value = fmt.Sprintf("m.E%d()", i)
		case wasm.ExportMemory:
			value = "m.LinkedMemory()"
			if m.MemorySpace()[0].Limits.Shared {
				value = "m.Memory()"
			}
		case wasm.ExportGlobal:
			if e.Index < m.NumImportedGlobals {
				value = globals[e.Index]
			} else if g := m.Globals[e.Index-m.NumImportedGlobals].Type; g.Mutable && !g.Type.IsRef() {
				value = fmt.Sprintf("&m.g%d", e.Index)
			} else {
				value = fmt.Sprintf("pointer(m.E%d())", i)
			}
		default:
			continue
		}
		fmt.Fprintf(&exports, "\t\t%q: func() any { return %s },\n", e.Name, value)
	}
	return fmt.Sprintf(`package %s

import "reflect"

type imports struct {
%s}

%s
func pointer[T any](v T) *T { return &v }

func Instantiate(link func(module, name string) any) map[string]func() any {
	var host imports
%s	// The constructor takes no host if the module uses nothing of it.
	args := []any{%s}
	constructor := reflect.ValueOf(%s)
	var in []reflect.Value
	for _, arg := range args[len(args)-constructor.Type().NumIn():] {
		in = append(in, reflect.ValueOf(arg))
	}
	m, _ := constructor.Call(in)[0].Interface().(*Module)
	_ = m
%s	return map[string]func() any{
%s	}
}
`, pkg, &fields, &methods, &links, args, constructor, linkTags, &exports)
}

// knownFailures are the commands that do not have the expected outcome. None is
// in a line with several commands, of which core/left-to-right has some.
var knownFailures = outcomes{
	{
		reason: "a load whose value nothing uses is left out, and its trap with it",
		lines: map[string][]int{
			"core/address": {
				201, 202, 203, 204, 205, 207, 208, 209, 210, 211, 496, 497, 498, 499, 500, 501, 502, 504, 505, 506,
				507, 508, 509, 510, 559, 560, 609, 610,
			},
			"core/address64": {
				194, 195, 196, 197, 198, 200, 201, 202, 203, 204, 474, 475, 476, 477, 478, 479, 480, 482, 483, 484,
				485, 486, 487, 488, 534, 535, 581, 582,
			},
			"core/traps": {78, 79, 80, 81, 82, 83, 84, 85, 86, 87, 88, 89, 90, 91},
		},
	},
	{
		reason: "signaling NaNs: the Go compiler leaves out operations such as x*1, which make a NaN quiet",
		lines: map[string][]int{
			"core/float_exprs": {106, 107, 136, 137, 148, 149, 172, 173, 2405, 2406, 2407, 2408, 2411, 2412, 2413, 2414},
		},
	},
	{
		reason: "data segments: one that does not fit traps before the others are copied and the globals are set",
		lines:  map[string][]int{"core/linking": {440}},
	},
	{
		reason: "a module that shares no tag does not catch an exception of another instance with its catch_all",
		lines:  map[string][]int{"core/try_table": {455}, "legacy/try_catch": {245}},
	},
	{
		reason: "a module that would have changed another one's memory or table has more than one memory (see knownModules)",
		lines:  map[string][]int{"core/linking0": {42}, "core/load1": {25, 26, 27, 28, 29}},
	},
}
