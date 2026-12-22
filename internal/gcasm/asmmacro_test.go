package gcasm

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

var asmDefineRe = regexp.MustCompile(`^#define (\S+) (\S+)$`)

// isAsmIdentRune reports whether the assembler's lexer reads r, at index i
// of an identifier, as part of it (cmd/asm/internal/lex's isIdentRune).
func isAsmIdentRune(r rune, i int) bool {
	return unicode.IsLetter(r) || r == '_' || r == '·' || r == '∕' || (i > 0 && unicode.IsDigit(r))
}

// expandAsmMacros returns src as the assembler's preprocessor reads it:
// each #define line left empty (so every other line keeps its number) and
// each identifier that names a macro replaced by the macro's body.
// Comments are copied as they are. It also returns the macros.
func expandAsmMacros(src string) (string, map[string]string) {
	macros := map[string]string{}
	lines := strings.Split(src, "\n")
	for i, ln := range lines {
		if m := asmDefineRe.FindStringSubmatch(ln); m != nil {
			macros[m[1]] = m[2]
			lines[i] = ""
		}
	}
	var b strings.Builder
	for i, ln := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		code, comment := ln, ""
		if c := strings.Index(ln, "//"); c >= 0 {
			code, comment = ln[:c], ln[c:]
		}
		rs := []rune(code)
		for j := 0; j < len(rs); {
			if !isAsmIdentRune(rs[j], 0) {
				b.WriteRune(rs[j])
				j++
				continue
			}
			k := j + 1
			for k < len(rs) && isAsmIdentRune(rs[k], k-j) {
				k++
			}
			tok := string(rs[j:k])
			if body, ok := macros[tok]; ok {
				tok = body
			}
			b.WriteString(tok)
			j = k
		}
		b.WriteString(comment)
	}
	return b.String(), macros
}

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
// its macros; it is applied to text expandAsmMacros returns.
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
			arch := strings.TrimSuffix(filepath.Base(name), ".s")
			if !strings.HasSuffix(name, ".s") || (arch != "amd64" && arch != "arm64") {
				continue
			}
			expanded, macros := expandAsmMacros(string(data))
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
				used[k[:2]] = true
			}
			pkgPath := importPath
			if d := filepath.Dir(name); d != "." {
				pkgPath += "/" + d
			}
			objs := make([][]byte, 2)
			for i, text := range []string{string(data), expanded} {
				dir := t.TempDir()
				src := filepath.Join(dir, arch+".s")
				if err := os.WriteFile(src, []byte(text), 0o644); err != nil {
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
	stems := []string{"Fn", "Hp", "To", "Tb", "Ts", "Ty", "Ls"}
	// gc reads runtime·x86HasPOPCNT only below GOAMD64=v2, and the
	// capture compiles at the GOAMD64 of the environment.
	amd64Level, err := exec.Command("go", "env", "GOAMD64").Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(amd64Level)) == "v1" {
		stems = append(stems, "Po")
	}
	for _, stem := range stems {
		if !used[stem] {
			t.Errorf("no file names a symbol by a %s macro; the fixtures no longer exercise it", stem)
		}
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
