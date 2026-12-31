package gcasm

import (
	"slices"
	"strings"
	"testing"
)

// TestWriteDecls pins how a package's declarations split between the
// shared decls.go and the per-architecture files: what both architectures
// declare alike is written once, a declaration that differs or that only
// one architecture makes stays in that architecture's file, and each file
// imports what its own declarations use.
func TestWriteDecls(t *testing.T) {
	pd := func(arch string, parts ...declPart) *pkgDecls {
		return &pkgDecls{constraint: "(linux || darwin) && " + arch, pkgName: "p1", baseImport: "example.com/m/base", parts: parts}
	}
	shared := declPart{key: "Fn1", text: "func Fn1(m *base.Module)\n"}
	out := map[string][]byte{}
	writeDecls(out, "p1/", map[string]*pkgDecls{
		"amd64": pd("amd64", shared,
			declPart{key: "Fn2", text: "func Fn2(m *base.Module) { _ = math.Pi }\n", imports: []goImport{{path: "math"}, {path: "example.com/m/base", name: "base"}, {path: "unsafe", name: "p"}}},
			declPart{key: "gcasmH0", text: "func gcasmH0() {}\n"}),
		"arm64": pd("arm64", shared,
			declPart{key: "Fn2", text: "func Fn2(m *base.Module)\n"},
			declPart{key: "gcasmBitsOnesCount64", text: "func gcasmBitsOnesCount64(x uint64) int { return bits.OnesCount64(x) }\n", imports: []goImport{{path: "math/bits"}}}),
	})
	if len(out) != 3 {
		t.Fatalf("got files %v, want decls.go, decls_amd64.go, decls_arm64.go", keysOf(out))
	}
	for name, want := range map[string]struct {
		tag      string
		has, not []string
	}{
		"p1/decls.go":       {"(linux || darwin) && amd64 || (linux || darwin) && arm64", []string{"func Fn1("}, []string{"Fn2", "gcasmH0", "gcasmBits", `"math`}},
		"p1/decls_amd64.go": {"(linux || darwin) && amd64", []string{"func Fn2(m *base.Module) {", "func gcasmH0(", "import (\n\t\"math\"\n\t\"unsafe\"\n\tp \"unsafe\"\n\n\tbase \"example.com/m/base\"\n)\n"}, []string{"Fn1"}},
		"p1/decls_arm64.go": {"(linux || darwin) && arm64", []string{"func Fn2(m *base.Module)\n", "func gcasmBitsOnesCount64(", "import (\n\t\"math/bits\"\n\t\"unsafe\"\n\n"}, []string{"Fn1", "gcasmH0"}},
	} {
		src := string(out[name])
		if !strings.HasPrefix(src, "//go:build "+want.tag+"\n") {
			t.Errorf("%s: build line %q, want %q", name, strings.SplitN(src, "\n", 2)[0], want.tag)
		}
		if !strings.Contains(src, "base \"example.com/m/base\"") || !strings.Contains(src, "var _ = base.Module{}") {
			t.Errorf("%s: no base import:\n%s", name, src)
		}
		for _, s := range want.has {
			if !strings.Contains(src, s) {
				t.Errorf("%s: missing %q:\n%s", name, s, src)
			}
		}
		for _, s := range want.not {
			if strings.Contains(src, s) {
				t.Errorf("%s: holds %q:\n%s", name, s, src)
			}
		}
	}
}

// TestImportsUsedBy: the imports of a function are those of its file whose
// name it uses as a package, whatever else has that name.
func TestImportsUsedBy(t *testing.T) {
	const file = `package p1

import (
	"math"
	"math/bits"
	p "unsafe"
	base "example.com/m/base"
	_ "example.com/m/p0"
)
`
	for _, tc := range []struct {
		body string
		want []goImport
	}{
		{"func Fn1(m *base.Module) int32 { return *I(p.Add(m.M, 4)) }", []goImport{{"unsafe", "p"}, {"example.com/m/base", "base"}}},
		{"func Fn2(x float64) (float64, int) { return math.Sqrt(x), bits.Len(1) }", []goImport{{"math", ""}, {"math/bits", ""}}},
		{"func Fn3(m int) int { bits := `p.math.`; return len(bits) + m }", nil},
	} {
		got, err := importsUsedBy(tc.body, []byte(file))
		if err != nil {
			t.Errorf("%s: %v", tc.body, err)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.body, got, tc.want)
		}
	}
	if _, err := importsUsedBy("func", []byte(file)); err == nil {
		t.Error("a body that is no function: no error")
	}
	if _, err := importsUsedBy("func f() {}", []byte("package")); err == nil {
		t.Error("a file that is none: no error")
	}
}

func keysOf(m map[string][]byte) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
