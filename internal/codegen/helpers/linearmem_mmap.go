//go:build unix && !linux && !darwin

package helpers

import "syscall"

// Unix hosts other than linux and darwin map shared images without a
// reservation (see linearmem_other.go).

func mapLinearMemory(fd, length, flags int) ([]byte, error) {
	return syscall.Mmap(fd, 0, length, syscall.PROT_READ|syscall.PROT_WRITE, flags)
}

// unmapLinearMemory unmaps a mapping from mapLinearMemory.
func unmapLinearMemory(mem []byte) error { return syscall.Munmap(mem[:cap(mem)]) }
