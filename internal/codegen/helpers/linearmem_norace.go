//go:build (linux || darwin) && !race

package helpers

import "syscall"

// mapAddressSpace is syscall.Mmap of length bytes from offset 0 of fd,
// wherever the kernel puts it (linearmem_race.go: the race detector cares
// where).
func mapAddressSpace(fd, length, prot, flags int) ([]byte, error) {
	return syscall.Mmap(fd, 0, length, prot, flags)
}
