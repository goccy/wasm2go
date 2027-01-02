package gcasm

import (
	"bytes"
	"os"
	"os/exec"
	"path"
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
			shared := tree[path.Join(path.Dir(name), "macros.h")]
			if len(shared) > 0 {
				used["macros.h"] = true
			}
			// The lines keep their numbers with the shared macros after them.
			expanded, macros := testfixture.ExpandAsmMacros(string(data) + string(shared))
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
			for k := range macros {
				// The names that asmText gives in files this small are
				// shorter.
				if len(k) > 2 {
					used[k[:2]] = true
				} else {
					used["text"] = true
				}
			}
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
				if err := os.WriteFile(filepath.Join(dir, "macros.h"), shared, 0o644); err != nil {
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
	for _, stem := range []string{"Fn", "Hp", "To", "Tb", "Ts", "Ty", "Ls", "Po", "text", "macros.h"} {
		if !used[stem] {
			t.Errorf("no file has %s; the fixtures no longer exercise it", stem)
		}
	}
}

// TestTextMacrosExpandToSpelled: the macros compactAsm defines stand for
// what they replace, and replace nothing else. The assembly of each
// fixture's bundle, with its macros expanded and one instruction to a
// line again, is compacted with and without macros; with its macros
// expanded, the first text is the second. (Comparing a file's object with
// the object of its own expansion, as TestAsmMacrosAssembleSame does,
// cannot show a macro that is defined as something else, or that replaces
// an identifier of the file.)
func TestTextMacrosExpandToSpelled(t *testing.T) {
	const importPath = "github.com/gentest/pkg"
	named := 0
	for _, fixture := range []string{"cg_indirect", "cg_memops", "cg_numerics", "cg_mem64"} {
		tree := macroBundleTree(t, fixture, importPath, 64)
		for name, data := range tree {
			if !strings.HasSuffix(name, ".h") || path.Base(name) == "macros.h" {
				continue
			}
			expanded, _ := testfixture.ExpandAsmMacros(string(tree[path.Join(path.Dir(name), "macros.h")]) + string(data))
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
				t.Errorf("%s/%s: the text with its macros expanded is not the text without them", fixture, name)
			}
			if size := len(macros.defines() + compacted); size > len(spelled) {
				t.Errorf("%s/%s: %d bytes with macros, %d without them", fixture, name, size, len(spelled))
			}
		}
	}
	if named == 0 {
		t.Error("no macro is defined; the fixtures no longer exercise them")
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
