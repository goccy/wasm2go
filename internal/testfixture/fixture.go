// Package testfixture compiles .wat test fixtures to wasm on demand.
// It is a non-test package so that any test binary in the module can import it.
package testfixture

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode"
	"unicode/utf8"
)

// The go commands that a test starts find a package in the build cache by its
// directory too, which is a new one in each run of the tests. With -trimpath
// they find it by its path and its files alone. A go test would then find its
// earlier result as well: with -count=1 it runs.
func init() {
	if err := os.Setenv("GOFLAGS", strings.TrimSpace(os.Getenv("GOFLAGS")+" -trimpath -count=1")); err != nil {
		panic(err)
	}
}

var (
	cacheMu sync.Mutex
	cache   = map[string][]byte{}
)

// Wasm compiles testdata/<basename>.wat via wat2wasm and returns the wasm bytes.
// name may include or omit the .wasm or .wat extension — both are accepted and
// stripped to derive the bare basename.
// Results are cached per-process so each fixture is compiled at most once.
func Wasm(t testing.TB, name string) []byte {
	t.Helper()

	// Strip known extensions to get the bare basename.
	base := name
	if strings.HasSuffix(base, ".wasm") {
		base = strings.TrimSuffix(base, ".wasm")
	} else if strings.HasSuffix(base, ".wat") {
		base = strings.TrimSuffix(base, ".wat")
	}

	cacheMu.Lock()
	defer cacheMu.Unlock()
	if data, ok := cache[base]; ok {
		return data
	}

	root := repoRoot()
	watPath := filepath.Join(root, "testdata", base+".wat")
	if _, err := os.Stat(watPath); err != nil {
		t.Fatalf("testfixture: wat source not found: %s", watPath)
	}

	cache[base] = compile(t, watPath)
	return cache[base]
}

// WasmOf compiles the module src, in the text format, for a test that makes
// the module it needs.
func WasmOf(t testing.TB, src string) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "module.wat")
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatalf("testfixture: %v", err)
	}
	return compile(t, path)
}

func compile(t testing.TB, watPath string) []byte {
	t.Helper()
	flags, err := wat2wasmFlags()
	if err != nil {
		t.Fatalf("testfixture: %v", err)
	}
	cmd := exec.Command("wat2wasm", slices.Concat(flags, []string{"--output=-", watPath})...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("testfixture: wat2wasm %s: %v\n%s", filepath.Base(watPath), err, stderr.String())
	}
	return stdout.Bytes()
}

var wat2wasmFlags = sync.OnceValues(func() ([]string, error) { return WabtFlags("wat2wasm") })

// WabtFlags returns the flags that enable the features the fixtures use
// (exception handling, threads, memory64, tail calls) in the installed version
// of a command of wabt: one that enables a feature by default lists --disable-X
// instead of --enable-X, and is given nothing for it.
func WabtFlags(command string) ([]string, error) {
	help, err := exec.Command(command, "--help").Output()
	if err != nil {
		return nil, fmt.Errorf("%s --help: %w", command, err)
	}
	return flagsOf(help, "--enable-exceptions", "--enable-threads", "--enable-memory64", "--enable-tail-call"), nil
}

// flagsOf returns those of flags that the help text of a command lists.
func flagsOf(help []byte, flags ...string) []string {
	listed := map[string]bool{}
	for _, word := range strings.Fields(string(help)) {
		listed[word] = true
	}
	var out []string
	for _, f := range flags {
		if listed[f] {
			out = append(out, f)
		}
	}
	return out
}

// WasmPath compiles testdata/<basename>.wat and writes the result to a
// temporary file whose path is returned. The file is owned by t.TempDir()
// and is cleaned up when the test ends. This is useful for tests that must
// hand a file path to an external binary (e.g. the wasm2go CLI).
func WasmPath(t testing.TB, name string) string {
	t.Helper()
	data := Wasm(t, name)

	// Derive a clean basename for the temp-file name.
	base := name
	if strings.HasSuffix(base, ".wasm") {
		base = strings.TrimSuffix(base, ".wasm")
	} else if strings.HasSuffix(base, ".wat") {
		base = strings.TrimSuffix(base, ".wat")
	}

	dir := t.TempDir()
	p := filepath.Join(dir, base+".wasm")
	if err := os.WriteFile(p, data, 0600); err != nil {
		t.Fatalf("testfixture: write temp wasm %s: %v", base, err)
	}
	return p
}

// repoRoot locates the repository root by walking up from this source file
// until it finds a directory containing go.mod.
func repoRoot() string {
	// runtime.Caller(0) gives the absolute path of this source file.
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		panic("testfixture: runtime.Caller failed")
	}
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			panic(fmt.Sprintf("testfixture: go.mod not found above %s", filepath.Dir(file)))
		}
		dir = parent
	}
}

var asmDefineRe = regexp.MustCompile(`^#define (\S+) (.+)$`)

// IsAsmIdentRune reports whether the assembler's lexer reads r, at index i
// of an identifier, as part of it (cmd/asm/internal/lex's isIdentRune).
func IsAsmIdentRune(r rune, i int) bool {
	return unicode.IsLetter(r) || r == '_' || r == '·' || r == '∕' || (i > 0 && unicode.IsDigit(r))
}

// AsmText returns what the assembly file name of a translation includes of the
// translation's own files: its macros, functions and data.
func AsmText(files map[string][]byte, name string) string {
	var text strings.Builder
	for line := range strings.Lines(string(files[name])) {
		if include, ok := strings.CutPrefix(line, "#include "); ok {
			if file, err := strconv.Unquote(strings.TrimSpace(include)); err == nil {
				text.Write(files[path.Join(path.Dir(name), file)])
			}
		}
	}
	return text.String()
}

// ExpandAsmMacros returns the text src of a generated assembly file as the
// assembler's preprocessor reads it: each #define line left empty (so
// every other line keeps its number) and each identifier that names a
// macro replaced by the macro's body, in which macros are replaced in
// turn. Comments are copied as they are. It also returns the macros. A
// test that reads the instructions of generated assembly reads them from
// this text: the file names what the instructions repeat by macros, and
// has no blanks for the eye, which this text has where gc prints them:
// after the mnemonic, and after each comma.
func ExpandAsmMacros(src string) (string, map[string]string) {
	macros := map[string]string{}
	lines := strings.Split(src, "\n")
	for i, ln := range lines {
		if m := asmDefineRe.FindStringSubmatch(ln); m != nil {
			macros[m[1]] = m[2]
			lines[i] = ""
		}
	}
	// A word is a run of an identifier's characters: an identifier, or what
	// starts with a number.
	isWord := func(tok string) bool {
		r, _ := utf8.DecodeRuneInString(tok)
		return IsAsmIdentRune(r, 1)
	}
	var toks []string
	var expand func(code string)
	expand = func(code string) {
		rs := []rune(code)
		for j := 0; j < len(rs); {
			k := j + 1
			for IsAsmIdentRune(rs[j], 1) && k < len(rs) && IsAsmIdentRune(rs[k], 1) {
				k++
			}
			tok := string(rs[j:k])
			if body, ok := macros[tok]; ok {
				expand(body)
			} else if tok != " " && tok != "\t" {
				toks = append(toks, tok)
			}
			j = k
		}
	}
	var b strings.Builder
	write := func() {
		mnemonic := true // whether no operand has started
		for i, tok := range toks {
			if i > 0 && toks[i-1] == ";" {
				mnemonic = true
			} else if i > 0 && tok != ";" {
				prev := toks[i-1]
				switch {
				case mnemonic && tok != ":" && tok != "." && prev != ".":
					mnemonic = false
					b.WriteByte(' ')
				case prev == ",", isWord(prev) && isWord(tok):
					b.WriteByte(' ')
				}
			}
			b.WriteString(tok)
		}
		toks = toks[:0]
	}
	for i, ln := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		code, comment := ln, ""
		if c := strings.Index(ln, "//"); c >= 0 {
			code, comment = ln[:c], ln[c:]
		}
		expand(code)
		write()
		if code != "" && comment != "" {
			b.WriteByte(' ')
		}
		b.WriteString(comment)
	}
	return b.String(), macros
}
