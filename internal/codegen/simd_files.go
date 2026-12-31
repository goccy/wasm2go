package codegen

import (
	_ "embed"
	"fmt"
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
func (t *translator) appendSimdHelperFiles(files map[string][]byte) error {
	dispatched := !t.opts.PureOnly && (t.opts.AsmOverrides != "" || len(t.directAsmSet) > 0)
	if !t.usesSimd && !dispatched {
		return nil
	}
	dir, pkg := "", t.opts.Package
	if t.multiPackage {
		dir, pkg = "base/", "base"
	}
	goFiles := func(srcs map[string]string) error {
		for name, src := range srcs {
			src = strings.Replace(src, "package helpers", "package "+pkg, 1)
			if t.multiPackage {
				src = strings.ReplaceAll(src, "simd_", "Simd_")
			}
			content, err := runtimeSource([]byte(src))
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			files[dir+name] = content
		}
		return nil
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
	asmFile("cpufeat_amd64.s", cpufeatAmd64AsmSrc)
	if err := goFiles(map[string]string{
		"cpufeat_arm64_darwin.go": cpufeatArm64DarwinSrc,
		"cpufeat_arm64_linux.go":  cpufeatArm64LinuxSrc,
		"cpufeat_arm64_other.go":  cpufeatArm64OtherSrc,
		"cpufeat_amd64.go":        cpufeatAmd64Src,
	}); err != nil || !t.usesSimd {
		return err
	}
	asmFile("simd_asm_arm64.s", simdAsmArm64Src)
	asmFile("simd_asm_amd64.s", simdAsmAmd64Src)
	return goFiles(map[string]string{
		"simd_scalar.go":            simdScalarSrc,
		"simd_pair.go":              simdPairSrc,
		"simd_fallback.go":          simdFallbackSrc,
		"simd_asm_decls_arm64.go":   simdAsmDeclsArm64Src,
		"simd_asm_decls_amd64.go":   simdAsmDeclsAmd64Src,
		"simd_scalar_rest_arm64.go": simdScalarRestArm64Src,
	})
}
