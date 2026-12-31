package helpers

import (
	"fmt"
	"math"
)

// heapLinearMemory returns a linear memory on the Go heap, for a host without
// reservations: a slice minBytes long with capBytes capacity. An int counts a
// slice's bytes: a memory longer than that (2 GiB on a 32-bit host) is
// refused, which memory.grow reports as -1, and a capacity past it, room to
// grow into, is left out.
func heapLinearMemory(minBytes, capBytes uint64) ([]byte, error) {
	if minBytes > math.MaxInt {
		return nil, fmt.Errorf("a linear memory of %d bytes is larger than this host's address space", minBytes)
	}
	if capBytes > math.MaxInt {
		capBytes = minBytes
	}
	return make([]byte, minBytes, capBytes), nil
}
