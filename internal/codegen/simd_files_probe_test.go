package codegen

import "testing"

// TestSimdHelperFileSetIncludesAmd64CPUFeat: the CPU feature detection
// goes with everything the gcasm backend dispatches on it, the SIMD helpers
// only with a module that uses them.
func TestSimdHelperFileSetIncludesAmd64CPUFeat(t *testing.T) {
	for _, tc := range []struct {
		name          string
		tr            translator
		feature, simd bool
	}{
		{name: "neither"},
		{"SIMD module", translator{usesSimd: true}, true, true},
		{"assembly overrides", translator{opts: Options{AsmOverrides: "overrides.json"}}, true, false},
		{"assembly overrides, pure", translator{opts: Options{AsmOverrides: "overrides.json", PureOnly: true}}, false, false},
		{"direct asm", translator{directAsmSet: map[string]bool{"fn0": true}}, true, false},
	} {
		tc.tr.opts.Package = "pkg"
		files := map[string][]byte{}
		if err := tc.tr.appendSimdHelperFiles(files); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		for _, f := range []struct {
			name string
			want bool
		}{
			{"cpufeat_amd64.go", tc.feature},
			{"cpufeat_amd64.s", tc.feature},
			{"cpufeat_amd64.h", tc.feature},
			{"cpufeat_arm64_linux.go", tc.feature},
			{"simd_asm_amd64.s", tc.simd},
			{"simd_asm_amd64.h", tc.simd},
			{"simd_scalar.go", tc.simd},
		} {
			if _, ok := files[f.name]; ok != f.want {
				t.Errorf("%s: %s is there: %v, want %v", tc.name, f.name, ok, f.want)
			}
		}
	}
}
