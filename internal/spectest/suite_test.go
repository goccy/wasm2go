// Package spectest tests the translator with the WebAssembly specification test
// suite.
package spectest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
)

// suiteEnv names the directory to keep the suite in, which is downloaded if it
// is not there. `make test-spec` sets it.
const suiteEnv = "WASM2GO_SPEC_SUITE"

// The suite is a commit of its repository, and what converts it a release of
// wasm-tools, pinned by the SHA-256 digests of the archives.
const (
	suiteRepository = "https://github.com/WebAssembly/testsuite"
	suiteCommit     = "8e2554a5363cfc97c12b99604cde12bd04c4e11c"
	toolsVersion    = "1.259.0"
)

// toolsDigests has the digests by the platform in the names of the archives.
var toolsDigests = map[string]string{
	"aarch64-linux": "9e1644f3841f2b783dd8af82de054667388e46689806fba4909ed45f3182800f",
	"aarch64-macos": "b662d939220b2c49ea9f1d81a19776e47d72bb5ba580f08107c7dc865e1f8c66",
	"x86_64-linux":  "3e9b374b4c7715b771b69bf0d65a337990ed4546ec5e97e01c0ff587dfc52160",
	"x86_64-macos":  "7ffdbb9f00207bd16e0612931c63ac1012255a0c805241b339dfe0cf39356a25",
}

// categories are the directories of the suite whose scripts are converted, by
// the first part of the scripts' names here. The others are of proposals that
// the translator does not have.
var categories = map[string]string{
	"core":                   ".",
	"custom":                 "custom",
	"legacy":                 "legacy",
	"threads":                "proposals/threads",
	"wide-arithmetic":        "proposals/wide-arithmetic",
	"wide-arithmetic-legacy": "proposals/wide-arithmetic/legacy",
}

// wabtScripts are the scripts that write the legacy exception instructions in
// the folded form, which wasm-tools has dropped. They take wast2json of wabt
// (make install/wat2wasm).
var wabtScripts = map[string]bool{
	"legacy/rethrow":      true,
	"legacy/throw":        true,
	"legacy/try_catch":    true,
	"legacy/try_delegate": true,
}

// unconvertedScripts are the scripts that neither tool parses: wabt has no
// subtypes, and wasm-tools none with two supertypes.
var unconvertedScripts = map[string]bool{"core/type-subtyping": true}

// script is a converted script of the suite.
type script struct {
	name string // category/name
	dir  string // where its modules are
	// Commands are the commands of the script.
	Commands []command `json:"commands"`
}

// command is a command of a script.
type command struct {
	Type     string `json:"type"`
	Line     int    `json:"line"`
	Filename string `json:"filename"`
	// Binary is the binary module, where Filename is a module in text.
	Binary string `json:"binary_filename"`
	// Text says why an assertion expects a module to be refused.
	Text string `json:"text"`
}

// wasmFile returns the name of the command's binary module, or "" if it has
// none: the scripts also test the parsers of the text format.
func (c command) wasmFile() string {
	for _, name := range []string{c.Binary, c.Filename} {
		if filepath.Ext(name) == ".wasm" {
			return name
		}
	}
	return ""
}

// loadSuite returns the scripts of the suite. It skips the test if no directory
// is set for them.
func loadSuite(t *testing.T) []script {
	t.Helper()
	keep := os.Getenv(suiteEnv)
	if keep == "" {
		t.Skipf("%s is not set: `make test-spec` runs the test", suiteEnv)
	}
	suite := filepath.Join(keep, suiteCommit+"-"+toolsVersion)
	if _, err := os.Stat(suite); errors.Is(err, os.ErrNotExist) {
		if err := fetchSuite(t.Context(), keep, suite); err != nil {
			t.Fatal(err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(suite, "*", "*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	var scripts []script
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		dir, name := filepath.Split(strings.TrimSuffix(file, ".json"))
		s := script{name: filepath.Base(filepath.Dir(filepath.Clean(dir))) + "/" + name, dir: dir}
		if err := json.Unmarshal(data, &s); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		scripts = append(scripts, s)
	}
	return scripts
}

// fetchSuite downloads and converts the suite, in a new directory in keep that
// it moves to suite when all is there. Each script is then a directory
// <category>/<name>, with the commands in <name>.json and the modules.
func fetchSuite(ctx context.Context, keep, suite string) (err error) {
	if err := os.MkdirAll(keep, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(keep, "fetch-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(tmp)) }()
	tools := filepath.Join(tmp, "wasm-tools")
	if err := downloadTools(ctx, tools); err != nil {
		return err
	}
	src, converted := filepath.Join(tmp, "testsuite"), filepath.Join(tmp, "converted")
	for _, args := range [][]string{
		{"init", "-q", src},
		{"-C", src, "fetch", "-q", "--depth", "1", suiteRepository, suiteCommit},
		{"-C", src, "checkout", "-q", "FETCH_HEAD"},
	} {
		if err := run(ctx, "git", args...); err != nil {
			return err
		}
	}

	files := map[string]string{} // by the names of the scripts
	for category, dir := range categories {
		found, err := filepath.Glob(filepath.Join(src, filepath.FromSlash(dir), "*.wast"))
		if err != nil {
			return err
		}
		if len(found) == 0 {
			return fmt.Errorf("the suite has no scripts in %s", dir)
		}
		for _, file := range found {
			name := category + "/" + strings.TrimSuffix(filepath.Base(file), ".wast")
			if !unconvertedScripts[name] {
				files[name] = file
			}
		}
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, runtime.GOMAXPROCS(0))
	var mu sync.Mutex
	var errs []error
	for name, file := range files {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			if err := convert(ctx, tools, file, name, filepath.Join(converted, filepath.FromSlash(name))); err != nil {
				mu.Lock()
				defer mu.Unlock()
				errs = append(errs, err)
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return os.Rename(converted, suite)
}

// convert converts the file of the script name to dir.
func convert(ctx context.Context, tools, file, name, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	out := filepath.Join(dir, path.Base(name)+".json")
	if wabtScripts[name] {
		flags, err := testfixture.WabtFlags("wast2json")
		if err != nil {
			return err
		}
		return run(ctx, "wast2json", append(flags, file, "-o", out)...)
	}
	return run(ctx, tools, "json-from-wast", file, "-o", out, "--wasm-dir", dir)
}

func run(ctx context.Context, bin string, args ...string) error {
	cmd := exec.CommandContext(ctx, bin, args...)
	// In a git hook, variables name the repository of the hook, which git would
	// take in place of the one in its arguments.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "GIT_") })
	if msg, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %w\n%s", bin, strings.Join(args, " "), err, msg)
	}
	return nil
}

// downloadTools writes the wasm-tools executable for the host to file.
func downloadTools(ctx context.Context, file string) error {
	arch := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
	system := map[string]string{"darwin": "macos", "linux": "linux"}[runtime.GOOS]
	platform := arch + "-" + system
	digest, ok := toolsDigests[platform]
	if !ok {
		return fmt.Errorf("no wasm-tools release for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	name := "wasm-tools-" + toolsVersion + "-" + platform
	url := "https://github.com/bytecodealliance/wasm-tools/releases/download/v" + toolsVersion + "/" + name + ".tar.gz"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	archive, err := io.ReadAll(resp.Body)
	if err := errors.Join(err, resp.Body.Close()); err != nil {
		return fmt.Errorf("%s: %w", url, err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	if sum := sha256.Sum256(archive); hex.EncodeToString(sum[:]) != digest {
		return fmt.Errorf("%s has the SHA-256 digest %x, not %s", url, sum, digest)
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return fmt.Errorf("%s: %w", url, err)
	}
	for tr := tar.NewReader(gz); ; {
		h, err := tr.Next()
		if err != nil {
			return fmt.Errorf("%s: %s: %w", url, name, err)
		}
		if h.Name != name+"/wasm-tools" {
			continue
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return fmt.Errorf("%s: %w", url, err)
		}
		return os.WriteFile(file, data, 0o755)
	}
}
