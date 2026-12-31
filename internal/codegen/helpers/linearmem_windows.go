package helpers

import (
	"syscall"
	"unsafe"
)

var linearMemoryDLL = syscall.NewLazyDLL("kernel32.dll")

// callVirtual calls one of the functions of kernel32.dll for pages. All of
// them return zero when they fail.
//
//go:uintptrescapes
func callVirtual(name string, args ...uintptr) (uintptr, error) {
	r, _, err := linearMemoryDLL.NewProc(name).Call(args...)
	if r == 0 {
		return 0, err
	}
	return r, nil
}

// reservePages reserves length bytes of address space, all of whose pages
// fault.
func reservePages(length int) ([]byte, error) {
	const reserve, noAccess = 0x2000, 0x01
	addr, err := callVirtual("VirtualAlloc", 0, uintptr(length), reserve, noAccess)
	if err != nil {
		return nil, err
	}
	// go vet takes unsafe.Pointer(addr) for a pointer that was hidden from
	// the garbage collector. This one is to memory that is not Go's.
	return unsafe.Slice(*(**byte)(unsafe.Pointer(&addr)), length), nil
}

// openPages makes the pages of mem readable and writable: as they were when
// closePages closed them, and zero before.
func openPages(mem []byte) error {
	const commit = 0x1000 // of pages that are committed, only the protection changes
	_, err := callVirtual("VirtualAlloc", uintptr(unsafe.Pointer(&mem[0])), uintptr(len(mem)), commit, syscall.PAGE_READWRITE)
	return err
}

func closePages(mem []byte) error {
	const noAccess = 0x01
	var old uint32
	_, err := callVirtual("VirtualProtect", uintptr(unsafe.Pointer(&mem[0])), uintptr(len(mem)), noAccess, uintptr(unsafe.Pointer(&old)))
	return err
}

// unmapPages gives a whole mapping back to the host.
func unmapPages(mem []byte) error {
	const release = 0x8000
	_, err := callVirtual("VirtualFree", uintptr(unsafe.Pointer(&mem[0])), 0, release)
	return err
}

// zeroLinearPages reports false: Windows does not replace pages with fresh
// ones in one step, so every zero fill is written.
func zeroLinearPages([]byte) bool { return false }
