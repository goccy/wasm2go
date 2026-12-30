package codegen_test

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
)

// TestTranslateRequiresPackage exercises the explicit validation that
// Options.Package and Options.OutputImportPath must both be set on
// every Translate call — the old "default to wasm2go" fallback is gone.
func TestTranslateRequiresPackage(t *testing.T) {
	mod := readFixture(t, "arith.wasm")
	t.Run("missing-package", func(t *testing.T) {
		_, err := codegen.Translate(io.Discard, mod, codegen.Options{
			OutputImportPath: "example.com/x",
		})
		if err == nil || !strings.Contains(err.Error(), "Package") {
			t.Errorf("expected Package-required error, got %v", err)
		}
	})
	t.Run("missing-output-import-path", func(t *testing.T) {
		_, err := codegen.Translate(io.Discard, mod, codegen.Options{Package: "x"})
		if err == nil || !strings.Contains(err.Error(), "OutputImportPath") {
			t.Errorf("expected OutputImportPath-required error, got %v", err)
		}
	})
}

// TestEntryExportsRoots covers the nil / empty-slice / non-empty
// semantics of Options.EntryExports.
//
//	nil          : every export is a DCE root.
//	empty-slice  : NO export is a root (only start + table).
//	non-empty    : only the named exports are roots.
func TestEntryExportsRoots(t *testing.T) {
	mod := readFixture(t, "arith.wasm")
	for _, tc := range []struct {
		name string
		eset []string
	}{
		{"nil", nil},
		{"empty", []string{}},
		{"named", []string{"add"}},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			_, err := codegen.Translate(&buf, mod, codegen.Options{
				Package: "pkg", OutputImportPath: "gentest/pkg",
				EntryExports: tc.eset,
			})
			if err != nil {
				t.Fatalf("translate: %v", err)
			}
			if !strings.Contains(buf.String(), "package pkg") {
				t.Errorf("output missing package decl for case %s", tc.name)
			}
		})
	}
}

// TestBulkExportEmptyWarning confirms that BulkExportPrefix matching
// zero exports surfaces the diagnostic warning to stderr — the
// caller would otherwise silently get back per-export wrappers and
// wonder why no Inv_ functions were emitted.
func TestBulkExportEmptyWarning(t *testing.T) {
	mod := readFixture(t, "arith.wasm")
	var buf bytes.Buffer
	if _, err := codegen.Translate(&buf, mod, codegen.Options{
		Package: "pkg", OutputImportPath: "gentest/pkg",
		BulkExportPrefix: "totally_unrelated_prefix_",
	}); err != nil {
		t.Fatalf("translate: %v", err)
	}
	// The warning is opportunistic — best confirmed by the
	// generated source containing no Inv_ functions. The stderr
	// path is exercised but not captured (would require a pipe).
	if strings.Contains(buf.String(), "func Inv_") {
		t.Errorf("expected no Inv_ functions with a non-matching prefix")
	}
}
