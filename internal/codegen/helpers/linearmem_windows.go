package helpers

import (
	"syscall"
	"unsafe"
)

// The functions of kernel32.dll for pages. All of them return zero when they
// fail. Each call of syscall.SyscallN has the arguments written out, which
// keeps them on the stack. (*syscall.LazyProc).Call has them in the heap, where
// a garbage collection can free them before the function reads them
// (go.dev/issue/83418).
var (
	linearMemoryDLL = syscall.NewLazyDLL("kernel32.dll")
	virtualAlloc    = linearMemoryDLL.NewProc("VirtualAlloc")
	virtualProtect  = linearMemoryDLL.NewProc("VirtualProtect")
	virtualFree     = linearMemoryDLL.NewProc("VirtualFree")
)

// reservePages reserves length bytes of address space, all of whose pages
// fault.
func reservePages(length int) ([]byte, error) {
	const reserve, noAccess = 0x2000, 0x01
	addr, _, err := syscall.SyscallN(virtualAlloc.Addr(), 0, uintptr(length), reserve, noAccess)
	if addr == 0 {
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
	if r, _, err := syscall.SyscallN(virtualAlloc.Addr(), uintptr(unsafe.Pointer(&mem[0])), uintptr(len(mem)), commit, syscall.PAGE_READWRITE); r == 0 {
		return err
	}
	return nil
}

func closePages(mem []byte) error {
	const noAccess = 0x01
	var old uint32
	if r, _, err := syscall.SyscallN(virtualProtect.Addr(), uintptr(unsafe.Pointer(&mem[0])), uintptr(len(mem)), noAccess, uintptr(unsafe.Pointer(&old))); r == 0 {
		return err
	}
	return nil
}

// unmapPages gives a whole mapping back to the host.
func unmapPages(mem []byte) error {
	const release = 0x8000
	if r, _, err := syscall.SyscallN(virtualFree.Addr(), uintptr(unsafe.Pointer(&mem[0])), 0, release); r == 0 {
		return err
	}
	return nil
}

// zeroLinearPages reports false: Windows does not replace pages with fresh
// ones in one step, so every zero fill is written.
func zeroLinearPages([]byte) bool { return false }
