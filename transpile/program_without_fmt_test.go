package transpile_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// TestProgramWithoutFmt requires that package fmt is in no program because of
// a module with a linear memory: the output imports it for no system, neither
// itself nor through another package, and it is not in the program for this
// one. runtime/debug does import it, for what the output does not use.
func TestProgramWithoutFmt(t *testing.T) {
	t.Parallel()
	for _, multi := range []bool{false, true} {
		dir, _ := writeProgram(t, testfixture.Wasm(t, "cg_memops.wasm"), transpile.Options{}, multi, `package main

import "prog/pkg"

func main() {
	m := pkg.New()
	println($CALL{LI32}(0))
}
`)
		for _, target := range []struct{ os, arch string }{
			{"linux", "arm64"},
			{"linux", "386"},
			{"darwin", "arm64"},
			{"windows", "amd64"},
			{"freebsd", "amd64"},
			{"js", "wasm"},
		} {
			list := exec.Command("go", "list", "-deps", "-f", `{{$p := .ImportPath}}{{range .Imports}}{{if eq . "fmt"}}{{$p}}{{end}}{{end}}`, ".")
			list.Dir = dir
			list.Env = append(os.Environ(), "GOOS="+target.os, "GOARCH="+target.arch, "CGO_ENABLED=0")
			out, err := list.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: go list: %v\n%s", target, err, out)
			}
			for _, importer := range strings.Fields(string(out)) {
				if importer != "runtime/debug" {
					t.Errorf("multi=%v, %v: %s imports fmt", multi, target, importer)
				}
			}
		}
		for _, args := range [][]string{{"build", "-o", "program", "."}, {"tool", "nm", "program"}} {
			cmd := exec.Command("go", args...)
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("go %v: %v\n%s", args, err, out)
			}
			if n := strings.Count(string(out), " fmt."); n > 0 { // the lines of nm end with the symbols
				t.Errorf("multi=%v: the program has %d symbols of fmt", multi, n)
			}
		}
	}
}
