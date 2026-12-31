//go:build !linux && !darwin && !windows

package helpers

// These hosts keep linear memory on the Go heap (heapLinearMemory). Nothing
// there confines an out-of-bounds guest access to the instance's own memory;
// see linearmem_guard.go for the guarded layout.
const guardedLinearMemory = false

// The rest is for reservations, of which these hosts have none.

func newLinearMemory(minBytes, limit uint64) (mem, reserve []byte, err error) { return nil, nil, nil }

func commitLinearMemory(reserve []byte, from, to uint64) error { return nil }

func decommitLinearMemory(reserve []byte, from, to uint64) error { return nil }

func releaseLinearMemory(mem []byte) {}

func linearMappingReservation([]byte) ([]byte, bool) { return nil, false }

func zeroLinearPages([]byte) bool { return false }
