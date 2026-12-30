package transpile_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/asmhost"
)

// requireIncludedBodies: no assembly file of a translation holds an
// instruction. Each is its head (the build constraint, the includes) and
// the #include of the file that holds its body, which the translation has
// too. The tools that lint assembly read the text of the .s files and do
// not follow an #include (go vet's asmdecl and framepointer, and the
// linters built on them), so they have nothing to report about generated
// assembly.
func requireIncludedBodies(t *testing.T, files map[string][]byte) {
	t.Helper()
	for name, data := range files {
		if filepath.Ext(name) != ".s" {
			continue
		}
		head, body := asmhost.SplitHead(string(data))
		if body != "" {
			t.Errorf("%s holds more than its head:\n%s", name, body)
		}
		include := "#include \"" + filepath.Base(asmhost.BodyFile(name)) + "\"\n"
		// A package without a body has the head alone.
		if strings.HasSuffix(head, include) && len(files[asmhost.BodyFile(name)]) == 0 {
			t.Errorf("%s includes %s, which the translation does not hold", name, asmhost.BodyFile(name))
		}
	}
}
