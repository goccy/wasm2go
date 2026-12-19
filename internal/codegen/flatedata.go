package codegen

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"go/ast"
	"go/token"
)

// flateDataName is the sidecar that holds the data segments when
// Options.CompressData is set.
const flateDataName = "data.bin.flate"

// passiveDataVar names the package-level function that returns the
// inflated passive data segments, once per process.
const passiveDataVar = "wasm2goPassiveData"

// dataSpan is one run of active data: the bytes that land at memOff.
type dataSpan struct {
	memOff int64
	bytes  []byte
}

// flateBlob is the content of data.bin.flate: two raw DEFLATE streams, one
// after the other.
//
//   - data[:activeLen] holds the active spans as records: the memory offset
//     and the length of the span, each a little-endian uint64, then the
//     bytes of the span. The inflateData helper reads it.
//   - data[activeLen:] holds the passive segments, end to end, passiveLen
//     bytes when inflated. The inflatePassiveData helper reads it.
//
// A stream is empty when it has nothing to hold.
type flateBlob struct {
	data       []byte
	activeLen  int
	passiveLen int
}

// newFlateBlob compresses the active spans and the passive bytes.
func newFlateBlob(spans []dataSpan, passive []byte) *flateBlob {
	var active []byte
	var hdr [16]byte
	for _, s := range spans {
		binary.LittleEndian.PutUint64(hdr[:8], uint64(s.memOff))
		binary.LittleEndian.PutUint64(hdr[8:], uint64(len(s.bytes)))
		active = append(active, hdr[:]...)
		active = append(active, s.bytes...)
	}
	fb := &flateBlob{passiveLen: len(passive)}
	if len(active) > 0 {
		fb.data = deflate(active)
	}
	fb.activeLen = len(fb.data)
	if len(passive) > 0 {
		fb.data = append(fb.data, deflate(passive)...)
	}
	return fb
}

// deflate compresses b at the best level of compress/flate.
func deflate(b []byte) []byte {
	var buf bytes.Buffer
	w, err := flate.NewWriter(&buf, flate.BestCompression)
	if err != nil {
		panic(err) // only for an invalid level
	}
	// A write to a bytes.Buffer does not fail, so neither can these.
	if _, err := w.Write(b); err != nil {
		panic(err)
	}
	if err := w.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// passiveDataDecl declares the function that inflates the passive data
// segments on its first call and returns the same bytes on every call:
//
//	var wasm2goPassiveData = sync.OnceValue(func() []byte {
//		return inflatePassiveData(wasm2goData_data_bin_flate[activeLen:], passiveLen)
//	})
//
// memory.init reads a passive segment at any time, and every instance reads
// the same bytes, so one copy serves the process.
func (t *translator) passiveDataDecl(fb *flateBlob) ast.Decl {
	t.use("sync")
	stream := &ast.SliceExpr{X: newID("wasm2goData_" + sanitizeFilename(flateDataName))}
	if fb.activeLen > 0 {
		stream.Low = uintLit(uint64(fb.activeLen))
	}
	inflate := &ast.CallExpr{
		Fun:  t.helperRef("inflatePassiveData"),
		Args: []ast.Expr{stream, uintLit(uint64(fb.passiveLen))},
	}
	fn := &ast.FuncLit{
		Type: &ast.FuncType{
			Params:  &ast.FieldList{},
			Results: &ast.FieldList{List: []*ast.Field{{Type: &ast.ArrayType{Elt: newID("byte")}}}},
		},
		Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{inflate}}}},
	}
	return &ast.GenDecl{
		Tok: token.VAR,
		Specs: []ast.Spec{&ast.ValueSpec{
			Names: []*ast.Ident{newID(passiveDataVar)},
			Values: []ast.Expr{&ast.CallExpr{
				Fun:  &ast.SelectorExpr{X: newID("sync"), Sel: newID("OnceValue")},
				Args: []ast.Expr{fn},
			}},
		}},
	}
}
