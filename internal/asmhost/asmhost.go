// Package asmhost says which hosts build the generated assembly, and which
// the Go bodies in its place: the build constraints of both, whose files
// different packages write.
//
// The assembly of an architecture is compiled once, for linux, and serves
// every GOAMD64 and GOARM64. For a wasm32 module it serves every OS too. A
// memory64 module's accesses are compared with the limit of the linear
// memory's reservation, on the hosts that have one, and with memory.size
// everywhere else (see codegen/emit_memguard.go); the assembly holds the
// first comparison only, so it is built just where there is a reservation:
// the hosts of helpers/linearmem_guard.go.
package asmhost

import "github.com/goccy/wasm2go/internal/wasm"

// reservedOS is the constraint of helpers/linearmem_guard.go.
const reservedOS = "linux || darwin"

// AsmConstraint is the build constraint of the files that hold or declare
// the assembly bodies of arch ("amd64" or "arm64"). It is a conjunction.
func AsmConstraint(m *wasm.Module, arch string) string {
	if m.Memory64() {
		return "(" + reservedOS + ") && " + arch
	}
	return arch
}

// GoConstraint is the build constraint of the files that hold the Go
// bodies: the hosts no AsmConstraint covers.
func GoConstraint(m *wasm.Module) string {
	if m.Memory64() {
		return "!(" + reservedOS + ") || !arm64 && !amd64"
	}
	return "!arm64 && !amd64"
}
