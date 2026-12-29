package codegen

import (
	_ "embed"
	"strings"

	"github.com/goccy/wasm2go/internal/asmhost"
)

// The SIMD helper implementation set. Unlike the name-filtered helpers in
// helpers.go, these ship as whole files: the pure lane ops have per-arch
// native bodies (simd_asm_*.s) selected by build tags. arm64 only compiles
// the scalar bodies its assembly does not cover
// (simd_scalar_rest_arm64.go, a few KB) — the full reference set in
// simd_scalar.go is tagged out there, since keeping generated Go small is
// the whole point of the asm backend. amd64 compiles the full set, which a
// CPU without AVX runs. tools/gen-simd-asm regenerates all of them.

//go:embed helpers/simd_scalar.go
var simdScalarSrc string

//go:embed helpers/simd_pair.go
var simdPairSrc string

//go:embed helpers/simd_fallback.go
var simdFallbackSrc string

//go:embed helpers/simd_asm_decls_arm64.go
var simdAsmDeclsArm64Src string

//go:embed helpers/simd_asm_decls_amd64.go
var simdAsmDeclsAmd64Src string

//go:embed helpers/simd_scalar_rest_arm64.go
var simdScalarRestArm64Src string

//go:embed helpers/simd_asm_arm64.s
var simdAsmArm64Src string

//go:embed helpers/cpufeat_arm64_darwin.go
var cpufeatArm64DarwinSrc string

//go:embed helpers/cpufeat_arm64_linux.go
var cpufeatArm64LinuxSrc string

//go:embed helpers/cpufeat_arm64_other.go
var cpufeatArm64OtherSrc string

//go:embed helpers/simd_asm_amd64.s
var simdAsmAmd64Src string

//go:embed helpers/cpufeat_amd64.go
var cpufeatAmd64Src string

//go:embed helpers/cpufeat_amd64.s
var cpufeatAmd64AsmSrc string

// appendSimdHelperFiles adds the SIMD helper files to the output tree when
// the module uses any SIMD helper. In multi-package mode the entry points
// are exported (simd_ → Simd_) to match helperRef's capitalized cross-
// package references; the internal utilities (simdToU8, simdConst*, ...)
// stay package-private either way.
//
// The CPU feature detection also goes with assembly overrides and
// direct-asm bodies, which are dispatched on it.
func (t *translator) appendSimdHelperFiles(files map[string][]byte) {
	dispatched := !t.opts.PureOnly && (t.opts.AsmOverrides != "" || len(t.directAsmSet) > 0)
	if !t.usesSimd && !dispatched {
		return
	}
	dir, pkg := "", t.opts.Package
	if t.multiPackage {
		dir, pkg = "base/", "base"
	}
	goFile := func(src string) []byte {
		src = strings.Replace(src, "package helpers", "package "+pkg, 1)
		if t.multiPackage {
			src = strings.ReplaceAll(src, "simd_", "Simd_")
		}
		return []byte(src)
	}
	// asmFile writes the assembly file name of the helpers' source src.
	asmFile := func(name, src string) {
		if t.multiPackage {
			src = strings.ReplaceAll(src, "simd_", "Simd_")
		}
		head, body := asmhost.SplitHead(src)
		files[dir+name] = []byte(asmhost.Stub(name, head))
		files[dir+asmhost.BodyFile(name)] = []byte(body)
	}
	files[dir+"cpufeat_arm64_darwin.go"] = goFile(cpufeatArm64DarwinSrc)
	files[dir+"cpufeat_arm64_linux.go"] = goFile(cpufeatArm64LinuxSrc)
	files[dir+"cpufeat_arm64_other.go"] = goFile(cpufeatArm64OtherSrc)
	files[dir+"cpufeat_amd64.go"] = goFile(cpufeatAmd64Src)
	asmFile("cpufeat_amd64.s", cpufeatAmd64AsmSrc)
	if !t.usesSimd {
		return
	}
	files[dir+"simd_scalar.go"] = goFile(simdScalarSrc)
	files[dir+"simd_pair.go"] = goFile(simdPairSrc)
	files[dir+"simd_fallback.go"] = goFile(simdFallbackSrc)
	files[dir+"simd_asm_decls_arm64.go"] = goFile(simdAsmDeclsArm64Src)
	files[dir+"simd_asm_decls_amd64.go"] = goFile(simdAsmDeclsAmd64Src)
	files[dir+"simd_scalar_rest_arm64.go"] = goFile(simdScalarRestArm64Src)
	asmFile("simd_asm_arm64.s", simdAsmArm64Src)
	asmFile("simd_asm_amd64.s", simdAsmAmd64Src)
}
