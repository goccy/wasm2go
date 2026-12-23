package gcasm

import (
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
			declPart{key: "Fn2", text: "func Fn2(m *base.Module) { _ = math.Pi }\n", std: []string{"math"}},
			declPart{key: "gcasmH0", text: "func gcasmH0() {}\n"}),
		"arm64": pd("arm64", shared,
			declPart{key: "Fn2", text: "func Fn2(m *base.Module)\n"},
			declPart{key: "gcasmBitsOnesCount64", text: "func gcasmBitsOnesCount64(x uint64) int { return bits.OnesCount64(x) }\n", std: []string{"math/bits"}}),
	})
	if len(out) != 3 {
		t.Fatalf("got files %v, want decls.go, decls_amd64.go, decls_arm64.go", keysOf(out))
	}
	for name, want := range map[string]struct {
		tag      string
		has, not []string
	}{
		"p1/decls.go":       {"(linux || darwin) && amd64 || (linux || darwin) && arm64", []string{"func Fn1("}, []string{"Fn2", "gcasmH0", "gcasmBits", `"math`}},
		"p1/decls_amd64.go": {"(linux || darwin) && amd64", []string{"func Fn2(m *base.Module) {", "func gcasmH0(", "\t\"math\"\n"}, []string{"Fn1", `"math/bits"`}},
		"p1/decls_arm64.go": {"(linux || darwin) && arm64", []string{"func Fn2(m *base.Module)\n", "func gcasmBitsOnesCount64(", "\t\"math/bits\"\n"}, []string{"Fn1", "gcasmH0", "\t\"math\"\n"}},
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

func keysOf(m map[string][]byte) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
