package gcasm

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// macroBundleTree returns the files the gcasm backend writes for a
// fixture translated into multi-package output under the chunk byte
// budget, with the fused SIMD regions the translator found.
func macroBundleTree(t *testing.T, fixture, importPath string, chunkBytes int) map[string][]byte {
	t.Helper()
	defer codegen.SetMultiPackageThreshold(chunkBytes)()
	mod, err := wasm.Parse(bytes.NewReader(testfixture.Wasm(t, fixture)))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	res, err := codegen.Translate(&buf, mod, codegen.Options{Package: "pkg", OutputImportPath: importPath})
	if err != nil {
		t.Fatal(err)
	}
	tree := map[string][]byte{}
	for name, data := range res.Sidecars {
		tree[name] = data
	}
	for name, data := range res.Files {
		tree[name] = data
	}
	files, _, err := Build(mod, buf.Bytes(), tree, importPath, res.FusedSimd, res.FusedLoops, nil, nil, Config{})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// macroShapeRe matches an identifier of the shape asmMacros reserves for
// its macros; it is applied to text testfixture.ExpandAsmMacros returns.
var macroShapeRe = regexp.MustCompile(`(^|[^A-Za-z0-9_·∕])([A-Z][a-z][A-Za-z0-9_]*)`)

// TestAsmMacrosAssembleSame: each .s file of a multi-package bundle
// assembles to the same object as its text with every macro replaced by
// the symbol it names, on amd64 and arm64; and outside the #define lines
// the bundle holds no identifier of a macro's shape but the macros
// themselves (nothing a macro could replace by accident). The fixtures
// make the files name through macros a remote function (a CALL and a
// trampoline's JMP), a helper wrapper, the trap helpers, the type
// descriptor vars and the runtime feature variables.
func TestAsmMacrosAssembleSame(t *testing.T) {
	if testing.Short() {
		t.Skip("assembles a bundle")
	}
	goroot, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	include := filepath.Join(strings.TrimSpace(string(goroot)), "pkg", "include")
	const importPath = "github.com/gentest/pkg"
	used := map[string]bool{}
	for _, tc := range []struct {
		fixture    string
		chunkBytes int
	}{
		{"cg_asm_macros", 64},
		{"cg_crosscall", 64},
		{"cg_crosscall_fallbackcaller", fallbackCallerChunkBytes},
		{"cg_indirect", 64},
		{"cg_memops", 64},
		{"cg_numerics", 64},
		{"cg_mem64", 64},
		{"cg_atomics_m64", 64},
	} {
		tree := macroBundleTree(t, tc.fixture, importPath, tc.chunkBytes)
		for name, data := range tree {
			// The body of an assembly file is in the file it includes.
			arch := strings.TrimSuffix(filepath.Base(name), ".h")
			if !strings.HasSuffix(name, ".h") || (arch != "amd64" && arch != "arm64") {
				continue
			}
			stub := tree[strings.TrimSuffix(name, ".h")+".s"]
			expanded, macros := testfixture.ExpandAsmMacros(string(data))
			for _, line := range strings.Split(expanded, "\n") {
				if c := strings.Index(line, "//"); c >= 0 {
					line = line[:c]
				}
				for _, m := range macroShapeRe.FindAllStringSubmatch(line, -1) {
					t.Errorf("%s/%s: identifier %s of a macro's shape is left after the macros are expanded", tc.fixture, name, m[2])
				}
			}
			if len(macros) == 0 {
				continue
			}
			for k, body := range macros {
				if isSymbolMacroBody(body) {
					used[k[:2]] = true
					continue
				}
				used["instruction"] = true
			}
			assertInstructionMacrosStandAlone(t, tc.fixture+"/"+name, string(data), macros)
			pkgPath := importPath
			if d := filepath.Dir(name); d != "." {
				pkgPath += "/" + d
			}
			objs := make([][]byte, 2)
			for i, text := range []string{string(data), expanded} {
				dir := t.TempDir()
				src := filepath.Join(dir, arch+".s")
				if err := os.WriteFile(src, stub, 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, arch+".h"), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
				obj := filepath.Join(dir, "out.o")
				cmd := exec.Command("go", "tool", "asm", "-p", pkgPath, "-trimpath", dir, "-I", include,
					"-D", "GOOS_linux", "-D", "GOARCH_"+arch, "-o", obj, src)
				cmd.Env = append(os.Environ(), "GOARCH="+arch, "GOOS=linux")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%s/%s: assemble: %v\n%s", tc.fixture, name, err, out)
				}
				if objs[i], err = os.ReadFile(obj); err != nil {
					t.Fatal(err)
				}
			}
			if !bytes.Equal(objs[0], objs[1]) {
				t.Errorf("%s/%s: the object assembled from the macros differs from the one assembled from the spelled symbols", tc.fixture, name)
			}
		}
	}
	for _, stem := range []string{"Fn", "Hp", "To", "Tb", "Ts", "Ty", "Ls", "Po", "instruction"} {
		if !used[stem] {
			t.Errorf("no file names a symbol by a %s macro; the fixtures no longer exercise it", stem)
		}
	}
}

// isSymbolMacroBody reports whether a macro's body is a symbol (·gcasmH0,
// runtime·arm64HasATOMICS, github·com∕user∕mod∕p3·Fn12) and not an
// instruction: a symbol is one identifier that holds a "·", and no
// instruction is (a mnemonic holds none, and an operand follows a
// space or a tab).
func isSymbolMacroBody(body string) bool {
	return strings.Contains(body, "·") && !strings.ContainsAny(body, " \t")
}

// lexerIdentifiers returns every identifier the assembler's lexer could
// read in text, found without asmIdentifiers, which the generator uses:
// from each character that can start an identifier, the longest run of
// identifier characters. (An identifier that starts inside a longer run
// is one the lexer reads only after a number; taking those too costs
// nothing here.)
func lexerIdentifiers(text string) map[string]bool {
	set := map[string]bool{}
	rs := []rune(text)
	for j := range rs {
		if !testfixture.IsAsmIdentRune(rs[j], 0) {
			continue
		}
		k := j + 1
		for k < len(rs) && testfixture.IsAsmIdentRune(rs[k], k-j) {
			k++
		}
		set[string(rs[j:k])] = true
	}
	return set
}

// assertInstructionMacrosStandAlone fails if the name of an instruction
// macro of the file src stands anywhere but where compactAsm writes it:
// as a whole instruction of a body (a line, or a part of one between
// semicolons). A name inside an instruction, in a label, on a TEXT or
// DATA line or in another macro's body would be an identifier of the file
// that the preprocessor replaces by the macro's instruction. This is what
// comparing the objects cannot show: ExpandAsmMacros replaces such an
// identifier as the preprocessor does.
func assertInstructionMacrosStandAlone(t *testing.T, file, src string, macros map[string]string) {
	t.Helper()
	instr := map[string]bool{}
	for k, body := range macros {
		if !isSymbolMacroBody(body) {
			instr[k] = true
		}
	}
	for k, body := range macros {
		for id := range lexerIdentifiers(body) {
			if instr[id] {
				t.Errorf("%s: the body of macro %s holds the instruction macro %s", file, k, id)
			}
		}
	}
	for _, line := range strings.Split(src, "\n") {
		if strings.HasPrefix(line, "#define ") {
			continue
		}
		for _, part := range strings.Split(line, ";") {
			if instr[part] {
				continue
			}
			for id := range lexerIdentifiers(part) {
				if instr[id] {
					t.Errorf("%s: %q holds the instruction macro %s", file, part, id)
				}
			}
		}
	}
}

// TestInstructionMacrosExpandToSpelled: the instruction macros compactAsm
// defines stand for the instructions they replace. The assembly of each
// fixture's bundle, with its macros expanded and one instruction to a
// line again, is compacted with and without instruction macros; with its
// macros expanded, the first text is the second. (Comparing a file's
// object with the object of its own expansion, as
// TestAsmMacrosAssembleSame does, cannot show a macro that is defined as
// another instruction.)
func TestInstructionMacrosExpandToSpelled(t *testing.T) {
	const importPath = "github.com/gentest/pkg"
	named := 0
	for _, fixture := range []string{"cg_indirect", "cg_memops", "cg_numerics", "cg_mem64"} {
		for name, data := range macroBundleTree(t, fixture, importPath, 64) {
			if !strings.HasSuffix(name, ".h") {
				continue
			}
			expanded, _ := testfixture.ExpandAsmMacros(string(data))
			var lines []string
			for _, line := range strings.Split(strings.TrimLeft(expanded, "\n"), "\n") {
				if line == "" || strings.HasPrefix(line, "TEXT ") || strings.HasPrefix(line, "DATA ") || strings.HasPrefix(line, "GLOBL ") || strings.Contains(line, "//") {
					lines = append(lines, line)
					continue
				}
				for _, instr := range strings.Split(line, ";") {
					lines = append(lines, "\t"+instr)
				}
			}
			text := strings.Join(lines, "\n")
			spelled := compactAsm(text, nil)
			macros := asmMacros{}
			compacted := compactAsm(text, macros)
			named += len(macros)
			got, _ := testfixture.ExpandAsmMacros(macros.defines() + compacted)
			if got = strings.TrimLeft(got, "\n"); got != spelled {
				t.Errorf("%s/%s: the text with its instruction macros expanded is not the text without them", fixture, name)
			}
		}
	}
	if named == 0 {
		t.Error("no instruction macro is defined; the fixtures no longer exercise them")
	}
}

func TestMacroPays(t *testing.T) {
	sym := "github·com∕gentest∕pkg∕p3·Fn12"
	if macroPays(1, "Fn12", sym) {
		t.Error("a macro for a symbol referenced once pays")
	}
	if !macroPays(2, "Fn12", sym) {
		t.Error("a macro for a long symbol referenced twice does not pay")
	}
}
