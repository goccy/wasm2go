package transpile_test

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// TestAsmHosts pins which hosts build the assembly bodies: every amd64 and
// arm64 one for a wasm32 module, and for a memory64 module those whose linear
// memory is a reservation, since the assembly compares an address with the
// reservation's limit and not with memory.size. Every host builds the package
// with exactly one of the two bodies.
func TestAsmHosts(t *testing.T) {
	const mainSrc = `package main

import "prog/pkg"

func main() { _ = pkg.New() }
`
	for _, module := range []struct {
		fixture string
		mem64   bool
	}{{"cg_memops.wasm", false}, {"cg_mem64_exact_bounds.wasm", true}} {
		for _, multi := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/multi=%v", module.fixture, multi), func(t *testing.T) {
				dir, _ := writeProgram(t, testfixture.Wasm(t, module.fixture), transpile.Options{}, multi, mainSrc)
				t.Parallel()
				for _, host := range []struct {
					os, arch, level string
					reserved, build bool
				}{
					{"linux", "amd64", "v1", true, false},
					{"linux", "amd64", "v3", true, true},
					{"linux", "arm64", "", true, false},
					{"darwin", "amd64", "v1", true, false},
					{"darwin", "arm64", "", true, false},
					{"windows", "amd64", "v1", true, false},
					{"windows", "amd64", "v2", true, false},
					{"windows", "arm64", "", true, true},
					{"freebsd", "amd64", "v1", false, true},
					{"openbsd", "arm64", "", false, false},
					{"linux", "386", "", false, false},
				} {
					env := append(os.Environ(), "GOOS="+host.os, "GOARCH="+host.arch, "GOAMD64="+host.level, "CGO_ENABLED=0")
					list := exec.Command("go", "list", "-f", "{{range .GoFiles}}{{.}} {{end}}{{range .SFiles}}{{.}} {{end}}", "./pkg/...")
					list.Dir, list.Env = dir, env
					out, err := list.CombinedOutput()
					if err != nil {
						t.Fatalf("%v: go list: %v\n%s", host, err, out)
					}
					files := strings.Fields(string(out))
					asm := slices.Contains(files, host.arch+".s")
					pure := slices.ContainsFunc(files, func(f string) bool {
						return strings.HasSuffix(f, "_pure.go") && f != "alias_pure.go"
					})
					if want := host.arch != "386" && (host.reserved || !module.mem64); asm != want || pure == want {
						t.Errorf("%v: assembly %v, Go bodies %v; want the assembly: %v", host, asm, pure, want)
					}
					// The tests that run programs build them for the system they
					// run on. Here they are built for some that CI has no job
					// for, one of them without a reservation, and at v3.
					if !host.build {
						continue
					}
					build := exec.Command("go", "build", "-o", os.DevNull, ".")
					build.Dir, build.Env = dir, env
					if out, err := build.CombinedOutput(); err != nil {
						t.Errorf("%v: go build: %v\n%s", host, err, out)
					}
				}
			})
		}
	}
}
