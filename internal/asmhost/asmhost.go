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

import (
	"path"
	"strings"

	"github.com/goccy/wasm2go/internal/wasm"
)

// reservedOS is the constraint of helpers/linearmem_guard.go.
const reservedOS = "linux || darwin || windows"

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

// JumpTables is the variable whose initialization fills the jump tables of a
// package's assembly. Where the module is one package, every build of it has
// the variable, and the constructors name it: Go then initializes it before a
// variable of the package that comes from one, such as var x = New().
const JumpTables = "gcasmJumpTables"

// NoJumpTables declares JumpTables where there are no jump tables.
const NoJumpTables = "\nvar " + JumpTables + " struct{}\n"

// An assembly file is written as two files: name.s, which holds the build
// constraint and the includes and then includes name.h, and name.h, which
// holds everything else (the macros, the functions, the data), except for
// macros that files of several architectures include from one file. The
// assembler reads them as one text. The tools that lint assembly from the
// text of the .s files (go vet's asmdecl and framepointer, and the linters
// built on them) do not follow an #include, so they find nothing to report
// in assembly that is generated and not theirs to judge.

// BodyFile returns the name of the file that holds the body of the
// assembly file name: x.s gives x.h.
func BodyFile(name string) string {
	return strings.TrimSuffix(name, ".s") + ".h"
}

// Stub returns the text of the assembly file name: head, then the
// #include of its body's file.
func Stub(name, head string) string {
	return head + "#include \"" + path.Base(BodyFile(name)) + "\"\n"
}

// SplitHead splits the text of a whole assembly file into its head (the
// leading lines that are empty, comments or includes) and its body, for a
// file that is written as it is read from a source file.
func SplitHead(src string) (head, body string) {
	end := 0
	for rest := src; rest != ""; {
		line, after, _ := strings.Cut(rest, "\n")
		if t := strings.TrimSpace(line); t != "" && !strings.HasPrefix(t, "//") && !strings.HasPrefix(t, "#include") {
			break
		}
		end = len(src) - len(after)
		rest = after
	}
	return src[:end], src[end:]
}
