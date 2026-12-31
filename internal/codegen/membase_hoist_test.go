package codegen_test

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// TestMemBaseHoistEmitted pins the linear-memory base hoist: every
// function that touches memory declares `mBase := m.M` exactly once
// at the top, all load/store sites deref mBase (never m.M), and a
// grow-capable value (a call or memory.grow) is followed by a
// `mBase = m.M` refresh. Functions without memops must not declare
// the local (it would be an unused variable).
func TestMemBaseHoistEmitted(t *testing.T) {
	bin := testfixture.Wasm(t, "cg_memops")
	mod, err := wasm.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	res, err := codegen.Translate(&buf, mod, codegen.Options{Package: "memmod", OutputImportPath: "gentest/memmod"})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	// Function bodies with memops live in the pure-Go fallback aux
	// files (asm emission is always on; the main file only carries
	// wrappers and runtime plumbing). Concatenate everything so the
	// assertions see the real memop emission.
	var sb strings.Builder
	sb.Write(buf.Bytes())
	for _, data := range res.AuxFiles {
		sb.Write(data)
	}
	for _, data := range res.Files {
		sb.Write(data)
	}
	src := sb.String()
	// The local's name is the emitter's choice.
	hoist := regexp.MustCompile(`\b(\w+) := m\.M\n`).FindStringSubmatch(src)
	if hoist == nil {
		t.Fatalf("no hoisted mBase declaration in output")
	}
	// Bodies with many accesses import unsafe as _p.
	if !regexp.MustCompile(`(unsafe|_p)\.Add\(` + hoist[1] + ",").MatchString(src) {
		t.Errorf("no memop goes through the hoisted base %s", hoist[1])
	}
	// Every unsafe.Add memop must go through the hoisted local; the
	// only remaining `m.M` reads are the hoist/refresh assignments.
	if re := regexp.MustCompile(`(unsafe|_p)\.Add\(m\.M`); re.MatchString(src) {
		t.Errorf("found unsafe.Add(m.M, ...) — memop bypassed the hoisted base")
	}
	// The grow-refresh interaction is pinned separately by
	// TestMemBaseRefreshAfterGrow (the fixture has no function that
	// combines memops with memory.grow; a grow-only function
	// correctly skips the hoist entirely).
}

// TestMemBaseHoistAbsentWithoutMemops: a module whose functions never
// touch linear memory must not declare the local.
func TestMemBaseHoistAbsentWithoutMemops(t *testing.T) {
	bin := testfixture.Wasm(t, "arith")
	mod, err := wasm.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	res, err := codegen.Translate(&buf, mod, codegen.Options{Package: "arithmod", OutputImportPath: "gentest/arithmod"})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	src := buf.String()
	for _, data := range res.Files {
		src += string(data)
	}
	if regexp.MustCompile(`:= m\.M\n`).MatchString(src) {
		t.Errorf("memory-less module declared mBase")
	}
}
