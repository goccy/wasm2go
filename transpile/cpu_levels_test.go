package transpile_test

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// cpuLevels lists, per architecture, the CPU levels the generated package
// dispatches its SIMD bodies on besides the host's own: each is the host
// without the feature that detect finds, and without those that build on it.
var cpuLevels = map[string][]struct{ name, detect string }{
	"amd64": {{"no AVX2", "detectAVX2()"}, {"no AVX", "detectAVX()"}},
	"arm64": {{"no dotprod", "detectDotProd()"}},
}

// goRunAtCPULevels builds the program in dir, runs it with args once per CPU
// level and returns the output of each run by the level's name, the host's
// own being "host". The program is built once, with feature vars that are
// also cleared by a variable of its environment, so that every body runs
// whatever the host has. A package without the feature vars has one level.
func goRunAtCPULevels(t *testing.T, dir string, args ...string) map[string]string {
	t.Helper()
	cleared := map[string]int{} // level → feature vars; empty without any
	if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !strings.HasPrefix(d.Name(), "cpufeat_"+runtime.GOARCH) || filepath.Ext(path) != ".go" {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, level := range cpuLevels[runtime.GOARCH] {
			detect := []byte("= " + level.detect)
			cleared[level.name] += bytes.Count(src, detect)
			src = bytes.Replace(src, detect, fmt.Appendf(nil, "= cpuLevel != %q && %s", level.name, level.detect), 1)
		}
		pkg := filepath.Dir(path)
		level := fmt.Appendf(nil, "package %s\n\nimport \"os\"\n\nvar cpuLevel = os.Getenv(\"CPU_LEVEL\")\n", filepath.Base(pkg))
		return errors.Join(os.WriteFile(path, src, 0o644), os.WriteFile(filepath.Join(pkg, "cpulevel.go"), level, 0o644))
	}); err != nil {
		t.Fatal(err)
	}
	levels := []string{"host"}
	if len(cleared) > 0 {
		for _, level := range cpuLevels[runtime.GOARCH] {
			if cleared[level.name] == 0 {
				t.Fatalf("no feature var is set by %s", level.detect)
			}
			levels = append(levels, level.name)
		}
	}
	const program = "program.exe" // Windows runs a file by its extension
	build := exec.Command("go", "build", "-o", program, ".")
	build.Dir = dir
	build.Env = append(os.Environ(), "GOARCH="+runtime.GOARCH)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	outs := map[string]string{}
	for _, level := range levels {
		cmd := exec.Command(filepath.Join(dir, program), args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "CPU_LEVEL="+level)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", level, err, out)
		}
		outs[level] = string(out)
	}
	return outs
}

// writeProgram translates bin with opts into package pkg of a module named
// prog, or into the one that opts name there, and writes it with mainSrc as a
// runnable program. $CALL{Name}( in mainSrc becomes a call of the export on the
// module m, which is a method in single-package output and a function in
// multi-package output. It requires what holds for the assembly of every
// translation, and returns the program's directory and the text of the
// package's assembly by its file's base name.
func writeProgram(t *testing.T, bin []byte, opts transpile.Options, multi bool, mainSrc string) (dir string, asm map[string]string) {
	t.Helper()
	if multi {
		opts = codegen.WithMultiPackageThreshold(opts, 64)
	}
	m, err := transpile.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	opts.Package = "pkg"
	if opts.OutputImportPath == "" {
		opts.OutputImportPath = "prog/pkg"
	}
	pkgDir := strings.TrimPrefix(opts.OutputImportPath, "prog/")
	var buf bytes.Buffer
	res, err := transpile.Translate(&buf, m, opts)
	if err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	write := func(rel string, data []byte) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", []byte("module prog\n\ngo 1.25.0\n"))
	call := strings.NewReplacer("$CALL{", "m.", "}(", "(")
	if multi {
		call = strings.NewReplacer("$CALL{", "pkg.", "}(", "(m, ")
	}
	write("main.go", []byte(call.Replace(mainSrc)))
	if buf.Len() > 0 {
		write(pkgDir+"/gen.go", buf.Bytes())
	}
	files := map[string][]byte{}
	for _, set := range []map[string][]byte{res.Files, res.Sidecars, res.AuxFiles} {
		maps.Copy(files, set)
	}
	asm = map[string]string{}
	for name, data := range files {
		write(pkgDir+"/"+name, data)
		// An assembly file's text is in the file it includes, with what its
		// instructions repeat behind macros.
		if base := filepath.Base(name); filepath.Ext(base) == ".h" {
			text, _ := testfixture.ExpandAsmMacros(string(data))
			asm[strings.TrimSuffix(base, ".h")+".s"] += text
		}
	}
	requireIncludedBodies(t, files)
	requireAmd64Baseline(t, files)
	return dir, asm
}

// requireSameAsPure runs the program at every CPU level, in single- and
// multi-package output, and requires the output of the pure Go bodies. It
// returns the assembly of both outputs. The test goes on in parallel.
func requireSameAsPure(t *testing.T, bin []byte, opts transpile.Options, mainSrc string) (single, multi map[string]string) {
	t.Helper()
	t.Parallel()
	multiDir, multi := writeProgram(t, bin, opts, true, mainSrc)
	singleDir, single := writeProgram(t, bin, opts, false, mainSrc)
	want := pureOutput(t, bin, opts, mainSrc)
	requireOutput(t, singleDir, want)
	requireOutput(t, multiDir, want)
	return single, multi
}

// requireSameAsPureInOnePackage is requireSameAsPure for the single-package
// output alone. It is for modules with a function for each instruction, which
// are costly to build: in the other output only the constants and the Go
// functions that the assembly calls have other names. TestVectorAsmControl and
// TestVectorAsmGoOperations use some of them in both.
func requireSameAsPureInOnePackage(t *testing.T, bin []byte, opts transpile.Options, mainSrc string) map[string]string {
	t.Helper()
	t.Parallel()
	dir, asm := writeProgram(t, bin, opts, false, mainSrc)
	requireOutput(t, dir, pureOutput(t, bin, opts, mainSrc))
	return asm
}

// pureOutput returns the output of the program with the pure Go bodies, whose
// loops are the module's own: the bodies of fused loops share the rewrite with
// the assembly.
func pureOutput(t *testing.T, bin []byte, opts transpile.Options, mainSrc string) string {
	t.Helper()
	opts.PureOnly, opts.FuseLoops = true, false
	dir, _ := writeProgram(t, bin, opts, false, mainSrc)
	return goRunAtCPULevels(t, dir)["host"]
}

// requireOutput runs the program in dir at every CPU level and requires the
// output want of each.
func requireOutput(t *testing.T, dir, want string) {
	t.Helper()
	for level, out := range goRunAtCPULevels(t, dir) {
		if out != want {
			t.Errorf("%s: got\n%s\nthe pure bodies give\n%s", level, out, want)
		}
	}
}

// fusedLoops counts the loops that the assembly fuses.
func fusedLoops(asm map[string]string) int {
	return len(fusedLoopLabel.FindAllString(asm[runtime.GOARCH+".s"], -1))
}

var fusedLoopLabel = regexp.MustCompile(`gcasmfxlm?[0-9]+:`)
