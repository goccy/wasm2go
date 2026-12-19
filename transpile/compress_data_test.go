package transpile_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/transpile"
)

// exportCall returns the call of an export on the instance m: a method in
// the single-package layout, a function of the package in the multi-package
// one.
type exportCall func(name string, args ...string) string

// A module translated with CompressData sees the same data segments as one
// translated without it: active ones in a memory64, in an imported memory
// and in a defined one, and passive ones that the start section installs
// in a shared memory with memory.init. Each runs with both backends, and in
// the single-package and the multi-package layouts.
func TestCompressDataKeepsTheDataSegments(t *testing.T) {
	for _, c := range []struct {
		fixture string
		entry   []string
		// single marks a fixture whose main only builds in the
		// single-package layout.
		single bool
		main   func(call exportCall) string
		want   string
	}{
		{
			fixture: "cg_mem64.wasm",
			entry:   []string{"dataseg", "vwiden"},
			main: func(call exportCall) string {
				return "\tm := pkg.New()\n\tfmt.Println(" + call("Dataseg") + ", " + call("Vwiden") + ")\n"
			},
			want: fmt.Sprintf("%d 8", int64(0x0807060504030201)),
		},
		{
			fixture: "cg_imported_memory.wasm",
			entry:   []string{"load"},
			single:  true,
			main: func(call exportCall) string {
				return "\tm := pkg.New(env{}, host{})\n\tfmt.Println(" + call("Load") + ")\n"
			},
			want: "42",
		},
		{
			fixture: "cg_passive_data.wasm",
			entry:   []string{"read_at"},
			main: func(call exportCall) string {
				return "\tm := pkg.New()\n\tfor _, a := range []int32{16, 20, 21, 27} {\n\t\tfmt.Print(" +
					call("ReadAt", "a") + ", \" \")\n\t}\n\tfmt.Println()\n"
			},
			want: "72 111 44 100",
		},
		{
			fixture: "datacoalesce.wasm",
			main: func(exportCall) string {
				return "\tm := pkg.New()\n\tmem := m.Memory()\n\tfmt.Printf(\"%q %q\\n\", mem[0:12], mem[100000:100002])\n"
			},
			want: `"AAAA\x00\x00\x00\x00BBBB" "CC"`,
		},
	} {
		for _, layout := range []string{"single", "multi"} {
			if layout == "multi" && c.single {
				continue
			}
			for _, backend := range []string{"pure", "asm"} {
				for _, compress := range []bool{false, true} {
					name := fmt.Sprintf("%s/%s/%s/compress=%v", c.fixture, layout, backend, compress)
					t.Run(name, func(t *testing.T) {
						threshold := 1 << 30
						call := func(name string, args ...string) string {
							return "m." + name + "(" + strings.Join(args, ", ") + ")"
						}
						if layout == "multi" {
							threshold = 0
							call = func(name string, args ...string) string {
								return "pkg." + name + "(" + strings.Join(append([]string{"m"}, args...), ", ") + ")"
							}
						}
						defer transpile.SetMultiPackageThreshold(threshold)()
						src := "package main\n\nimport (\n\t\"fmt\"\n\n\t\"m64test/pkg\"\n)\n\n"
						if c.fixture == "cg_imported_memory.wasm" {
							src += "type env struct{}\n\ntype host struct{}\n\n" +
								"func (host) Add(_ *pkg.Module, a, b int32) int32 { return a + b }\n\n"
						}
						src += "func main() {\n" + c.main(call) + "}\n"
						opts := transpile.Options{PureOnly: backend == "pure", EntryExports: c.entry, CompressData: compress}
						dir := buildMem64Main(t, c.fixture, src, opts)
						if got := runMem64(t, dir); got != c.want {
							t.Fatalf("results =\n%s\nwant\n%s", got, c.want)
						}
					})
				}
			}
		}
	}
}
