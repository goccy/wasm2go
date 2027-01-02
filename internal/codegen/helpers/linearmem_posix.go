//go:build linux || darwin

package helpers

import (
	"errors"
	"runtime"
	"strconv"
	"syscall"
	"unsafe"
)

// reservePages reserves length bytes of address space, all of whose pages
// fault.
func reservePages(length int) ([]byte, error) {
	return syscall.Mmap(-1, 0, length, syscall.PROT_NONE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
}

// openPages makes the pages of mem readable and writable: as they were when
// closePages closed them, and zero before.
func openPages(mem []byte) error {
	return syscall.Mprotect(mem, syscall.PROT_READ|syscall.PROT_WRITE)
}

func closePages(mem []byte) error { return syscall.Mprotect(mem, syscall.PROT_NONE) }

// unmapPages gives a whole mapping back to the host.
func unmapPages(mem []byte) error { return syscall.Munmap(mem) }

// mapLinearMemory maps length bytes of the file fd (-1 for anonymous
// memory) as a linear memory: the start of a guarded reservation like
// newLinearMemory's, and everything past length faults. flags selects
// MAP_PRIVATE (copy-on-write instances, memory of an instance's own) or
// MAP_SHARED (in-place image builds). The returned slice is exactly length
// long and wide, or as long as the memory's limit where length is more:
// memory.grow never passes the limit, so nothing past it is reachable.
// Where each instance has a limit of its own, the reservation is length
// plus the guard: an instance on the memory takes its length as its
// limit (maxMem). Release it with releaseLinearMemory.
func mapLinearMemory(fd, length, flags int) ([]byte, error) {
	if length <= 0 {
		// Nothing could release a mapping that its slice cannot locate.
		return nil, errors.New("linear memory of " + strconv.Itoa(length) + " bytes cannot be mapped")
	}
	if !guardedLinearMemory {
		return recordedMapping(func() ([]byte, error) {
			return syscall.Mmap(fd, 0, length, syscall.PROT_READ|syscall.PROT_WRITE, flags)
		})
	}
	if limit := linearMemoryLimit; uint64(length) > limit {
		length = int(limit)
	}
	size := linearMemoryReserve
	if linearMemoryInstanceLimit {
		size = uint64(length) + linearMemoryGuard
	}
	mem, err := recordedMapping(func() ([]byte, error) {
		return syscall.Mmap(fd, 0, int(size), syscall.PROT_NONE, flags)
	})
	if err != nil {
		return nil, err
	}
	if err := commitLinearMemory(mem, 0, uint64(length)); err != nil {
		return nil, errors.Join(err, unmapLinearMemory(mem))
	}
	return mem[:length:length], nil
}

// zeroLinearPages zeroes b, a part of a reservation newLinearMemory made
// (private anonymous memory), by giving the whole pages it spans back to the
// host and writing only the partial pages at either end; the pages read as
// zero and hold no memory until they are touched again. It reports false,
// having changed nothing, when b spans no whole page or the host refuses;
// the caller then writes the zeros itself.
//
// Linux discards the pages (madvise MADV_DONTNEED), which zeroes private
// anonymous memory and leaves the pages as they were when it fails. darwin's
// MADV_DONTNEED keeps what the pages hold, so there fresh pages are mapped
// over them (MAP_FIXED), which replaces them in one step and, when it fails,
// leaves the old ones in place. Only darwin's mmap system call takes its
// arguments in registers on every 64-bit host this file builds for (linux
// s390x reads them from memory), so Linux never makes it.
func zeroLinearPages(b []byte) bool {
	if !guardedLinearMemory {
		// No reservation is made here.
		return false
	}
	page := uintptr(syscall.Getpagesize())
	start := uintptr(unsafe.Pointer(unsafe.SliceData(b)))
	lo := (start+page-1)&^(page-1) - start
	hi := (start+uintptr(len(b)))&^(page-1) - start
	if hi <= lo {
		return false
	}
	if runtime.GOOS == "linux" {
		if _, _, errno := syscall.Syscall(syscall.SYS_MADVISE, start+lo, hi-lo, syscall.MADV_DONTNEED); errno != 0 {
			return false
		}
	} else {
		_, _, errno := syscall.Syscall6(syscall.SYS_MMAP, start+lo, hi-lo, syscall.PROT_READ|syscall.PROT_WRITE,
			syscall.MAP_PRIVATE|syscall.MAP_ANON|syscall.MAP_FIXED, ^uintptr(0), 0)
		if errno != 0 {
			return false
		}
	}
	clear(b[:lo])
	clear(b[hi:])
	return true
}
