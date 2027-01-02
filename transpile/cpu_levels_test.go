package transpile_test

import (
	"bytes"
	"errors"
	"fmt"
	"go/build"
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
// whatever the host has. A package without the feature vars has one level. A
// GOARCH in the environment of the test is the one that the program is for.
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
	cmd := exec.Command("go", "build", "-o", program, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOARCH="+build.Default.GOARCH)
	if out, err := cmd.CombinedOutput(); err != nil {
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
// package's assembly by its file's base name. What it writes may differ from that
// text by withSpoiledRegisters.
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
	for name := range files {
		if base := filepath.Base(name); filepath.Ext(base) == ".s" {
			text, _ := testfixture.ExpandAsmMacros(testfixture.AsmText(files, name))
			asm[base] += text
		}
	}
	requireIncludedBodies(t, files)
	requireAmd64Baseline(t, files)
	// Output of one package stays as it is: the tests run that of the translator, too.
	spoil := multi && runtime.GOARCH == "amd64" && len(ownAssembly(asm["amd64.s"])) > 0
	for name, data := range files {
		if base := filepath.Base(name); spoil && (base == "amd64.h" || base == "macros.h") {
			data = withSpoiledRegisters(data)
		}
		write(pkgDir+"/"+name, data)
	}
	return dir, asm
}

var asmFuncRe, asmRetRe = regexp.MustCompile(`(?m)^TEXT .*`), regexp.MustCompile(`\bRET\b`)

// withSpoiledRegisters returns assembly for amd64 in which every function leaves
// -1 in R14 and X15 when it starts and when it returns. The code of Go's compiler
// expects g and zero there, but a function whose body does not come from it may
// leave anything, and which one does depends on how many registers its values
// take: with this, no test depends on that to find code that relies on them after
// such a call. Output without such bodies may rely on them.
func withSpoiledRegisters(asm []byte) []byte {
	const spoil = "MOVQ $-1,R14;PCMPEQL X15,X15"
	asm = asmFuncRe.ReplaceAllFunc(asm, func(head []byte) []byte { return append(head[:len(head):len(head)], ";"+spoil...) })
	return asmRetRe.ReplaceAllLiteral(asm, []byte(spoil+";RET"))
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

// pureOutput returns the output of the program with the pure Go bodies.
func pureOutput(t *testing.T, bin []byte, opts transpile.Options, mainSrc string) string {
	t.Helper()
	opts.PureOnly = true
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
