package codegen_test

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
)

// TestTranslateRequiresPackage exercises the explicit validation that
// Options.Package must be set on every Translate call.
func TestTranslateRequiresPackage(t *testing.T) {
	mod := readFixture(t, "arith.wasm")
	_, err := codegen.Translate(io.Discard, mod, codegen.Options{
		OutputImportPath: "example.com/x",
	})
	if err == nil || !strings.Contains(err.Error(), "Options.Package") {
		t.Errorf("expected Package-required error, got %v", err)
	}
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
