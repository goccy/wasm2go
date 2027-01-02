package transpile_test

import (
	"os"
	"runtime"
	"testing"

	"github.com/goccy/wasm2go/internal/gcasm"
)

// TestMain leaves out the assembly of the architectures that the tests do not
// run on, which would double the time that they take: CI runs them on amd64
// and on arm64. TestAsmHosts and TestVectorAsmVet build the assembly of both.
func TestMain(m *testing.M) {
	gcasm.SetArchs(runtime.GOARCH)
	os.Exit(m.Run())
}
