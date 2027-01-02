package transpile_test

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

const (
	threadSpawnImport = `(import "wasi" "thread-spawn" (func $spawn (param i32) (result i32)))`
	threadStartExport = `(func (export "wasi_thread_start") (param i32 i32))`
	threadSpawnCall   = `(func (export "run") (result i32) (call $spawn (i32.const 1)))`
)

// A call of thread-spawn that the output could not make is an error of the
// translation.
func TestThreadsThatAreRefused(t *testing.T) {
	t.Parallel()
	const (
		noMemory = "import wasi.thread-spawn: threads need a memory"
		start    = "export wasi_thread_start: its parameters are not (i32, i32)"
		spawn    = "import wasi.thread-spawn: its type is not (i32) -> (i32)"
	)
	for _, c := range []struct{ name, module, want string }{
		{"no memory", threadSpawnImport + threadSpawnCall + threadStartExport, noMemory},
		{"no memory and no start", threadSpawnImport + threadSpawnCall, noMemory},
		{"no memory, thread-spawn in a table", threadSpawnImport + `(table 1 funcref) (elem (i32.const 0) $spawn)`, noMemory},
		{"no memory, thread-spawn as an export", threadSpawnImport + `(export "run" (func $spawn))`, noMemory},
		{"a start without the argument", threadSpawnImport + `(memory 1 4 shared) (func (export "wasi_thread_start") (param i32))`, start},
		{"a start with an argument thread-spawn does not take", `(import "wasi" "thread-spawn" (func (param i64) (result i32))) (memory 1 4 shared) ` + threadStartExport,
			"export wasi_thread_start: its parameters are not (i32, i64)"},
		{"thread-spawn without an argument", `(import "wasi" "thread-spawn" (func $spawn)) (memory 1 4 shared) (func (export "run") (call $spawn))`, spawn},
		{"thread-spawn as the start function", `(import "wasi" "thread-spawn" (func $spawn)) (memory 1 4 shared) (start $spawn)`, spawn},
		{"thread-spawn with a wide result", `(import "wasi" "thread-spawn" (func $spawn (param i32) (result i64))) (memory 1 4 shared) (func (export "run") (drop (call $spawn (i32.const 1))))`, spawn},
		{"two thread-spawns", threadSpawnImport + `(import "wasi_snapshot_preview1" "thread_spawn" (func $spawn64 (param i64) (result i32))) (memory 1 4 shared)
		  (func (export "run") (drop (call $spawn (i32.const 1))) (drop (call $spawn64 (i64.const 1))))`,
			"import wasi_snapshot_preview1.thread_spawn: its type is not (i32) -> (i32)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := transpile.Transpile(bytes.NewReader(testfixture.WasmOf(t, `(module `+c.module+`)`)), &bytes.Buffer{}, transpile.Options{Package: "pkg"})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want %q", err, c.want)
			}
		})
	}
}

// A thread-spawn that a module does not call needs no memory and no type, nor
// does a wasi_thread_start without a thread-spawn or a memory, and a module that
// calls it need not have a shared memory nor a wasi_thread_start. The results of
// wasi_thread_start are nobody's.
func TestModulesWithFewThreads(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module m64test\n\ngo 1.25.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pkgs := 0
	for _, module := range []string{
		threadStartExport,
		`(func (export "wasi_thread_start") (param i64) (result i32) (i32.const 1))`,
		threadSpawnImport,
		threadSpawnImport + threadStartExport,
		threadSpawnImport + `(func (export "wasi_thread_start") (param i32))`,
		threadSpawnImport + `(memory 1 4 shared)` + threadSpawnCall + `(func (export "wasi_thread_start") (param i32 i32) (result i32 i64) (i32.const 1) (i64.const 1))`,
		threadSpawnImport + `(memory 1 4)` + threadSpawnCall,
		threadSpawnImport + `(memory 1 4)` + threadSpawnCall + threadStartExport,
		threadSpawnImport + `(memory 1 4 shared)` + threadSpawnCall,
		`(import "wasi" "thread-spawn" (func $spawn (param i32))) (memory 1 4 shared) (func (export "run") (call $spawn (i32.const 1)))` + threadStartExport,
		threadSpawnImport + `(import "wasi_snapshot_preview1" "thread_spawn" (func (param i64) (result i32))) (memory 1 4 shared)` + threadSpawnCall + threadStartExport,
	} {
		for _, budget := range []bool{false, true} {
			for _, l := range layouts {
				pkgs++
				addTranslated(t, dir, fmt.Sprintf("pkg%d", pkgs), testfixture.WasmOf(t, `(module `+module+`(func (export "f")))`),
					codegen.WithMultiPackageThreshold(transpile.Options{PureOnly: true, StepBudget: budget}, l.packageBytes))
			}
		}
	}
	build := exec.Command("go", "build", "./...")
	build.Dir = dir
	if out, err := build.CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}
