//go:build (linux || darwin || windows) && race

package helpers

import (
	"testing"
	"unsafe"
)

// Under the race detector no reservation lands in the Go heap's window,
// however many there are (the kernel fills the address space in order on
// darwin and would reach it after a few).
func TestReservationsAvoidTheRaceHeap(t *testing.T) {
	var reserves [][]byte
	defer func() {
		for _, r := range reserves {
			releaseLinearMemory(r)
		}
	}()
	for range 64 {
		_, reserve, err := newLinearMemory(page, linearMemoryLimit)
		if err != nil {
			t.Fatal(err)
		}
		reserves = append(reserves, reserve)
		start := uintptr(unsafe.Pointer(unsafe.SliceData(reserve)))
		if start < raceHeapEnd && start+uintptr(len(reserve)) > raceHeapStart {
			t.Fatalf("reservation at %#x overlaps the race heap window", start)
		}
	}
}
