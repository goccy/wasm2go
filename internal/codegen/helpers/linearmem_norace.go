//go:build (linux || darwin || windows) && !race

package helpers

// placedMapping makes a mapping with mmap, wherever the host puts it
// (linearmem_race.go: the race detector cares where).
func placedMapping(mmap func() ([]byte, error)) ([]byte, error) { return mmap() }
