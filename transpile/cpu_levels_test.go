package transpile_test

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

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

// goRunAtCPULevels runs the program in dir (`go run . args...`) once per CPU
// level and returns the output of each run by the level's name, the host's
// own being "host". For the others the program is built with the feature var
// cleared, so that every body runs whatever the host has. A package without
// the feature vars has one level.
func goRunAtCPULevels(t *testing.T, dir string, args ...string) map[string]string {
	t.Helper()
	run := func(level string) string {
		cmd := exec.Command("go", append([]string{"run", "."}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOARCH="+runtime.GOARCH)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: go run: %v\n%s", level, err, out)
		}
		return string(out)
	}
	write := func(path string, data []byte) {
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	outs := map[string]string{"host": run("host")}
	detectors := map[string][]byte{} // path → source
	if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !strings.HasPrefix(d.Name(), "cpufeat_"+runtime.GOARCH) || filepath.Ext(path) != ".go" {
			return err
		}
		detectors[path], err = os.ReadFile(path)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(detectors) == 0 {
		return outs
	}
	for _, level := range cpuLevels[runtime.GOARCH] {
		cleared := 0
		for path, src := range detectors {
			cleared += bytes.Count(src, []byte("= "+level.detect))
			write(path, bytes.Replace(src, []byte("= "+level.detect), []byte("= false && "+level.detect), 1))
		}
		if cleared == 0 {
			t.Fatalf("no feature var is set by %s", level.detect)
		}
		outs[level.name] = run(level.name)
	}
	return outs
}

// writeProgram translates bin with opts into package pkg of a module named
// prog and writes it with mainSrc as a runnable program. $CALL{Name}( in
// mainSrc becomes a call of the export on the module m, which is a method in
// single-package output and a function in multi-package output. It returns
// the program's directory and the text of the package's assembly by its
// file's base name.
func writeProgram(t *testing.T, bin []byte, opts transpile.Options, multi bool, mainSrc string) (dir string, asm map[string]string) {
	t.Helper()
	if multi {
		defer transpile.SetMultiPackageThreshold(64)()
	}
	m, err := transpile.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	opts.Package, opts.OutputImportPath = "pkg", "prog/pkg"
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
		write("pkg/gen.go", buf.Bytes())
	}
	asm = map[string]string{}
	for _, set := range []map[string][]byte{res.Files, res.Sidecars, res.AuxFiles} {
		for name, data := range set {
			if len(data) == 0 {
				continue
			}
			write("pkg/"+name, data)
			// An assembly file's text is in the file it includes, with
			// the instructions it repeats behind macros.
			if base := filepath.Base(name); filepath.Ext(base) == ".h" {
				text, _ := testfixture.ExpandAsmMacros(string(data))
				asm[strings.TrimSuffix(base, ".h")+".s"] += text
			}
		}
	}
	return dir, asm
}

// requireSameAsPure runs the program at every CPU level, in single- and
// multi-package output, and requires the output of the pure Go bodies. It
// returns the assembly of both outputs.
func requireSameAsPure(t *testing.T, bin []byte, opts transpile.Options, mainSrc string) (single, multi map[string]string) {
	t.Helper()
	pure := opts
	pure.PureOnly = true
	dir, _ := writeProgram(t, bin, pure, false, mainSrc)
	want := goRunAtCPULevels(t, dir)["host"]
	for _, layout := range []struct {
		name  string
		multi bool
		asm   *map[string]string
	}{{"single", false, &single}, {"multi", true, &multi}} {
		var dir string
		dir, *layout.asm = writeProgram(t, bin, opts, layout.multi, mainSrc)
		for level, out := range goRunAtCPULevels(t, dir) {
			if out != want {
				t.Errorf("%s package, %s: got\n%s\nthe pure bodies give\n%s", layout.name, level, out, want)
			}
		}
	}
	return single, multi
}
