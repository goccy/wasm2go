package helpers

import (
	"errors"
	"math"
	"strconv"
)

// heapLinearMemory returns a linear memory on the Go heap, for a host without
// reservations: a slice minBytes long with capBytes capacity. An int counts a
// slice's bytes: a memory longer than that (2 GiB on a 32-bit host) is
// refused, which memory.grow reports as -1, and a capacity past it, room to
// grow into, is left out.
func heapLinearMemory(minBytes, capBytes uint64) ([]byte, error) {
	if minBytes > math.MaxInt {
		return nil, errors.New("a linear memory of " + string(strconv.AppendUint(nil, minBytes, 10)) + " bytes is larger than this host's address space")
	}
	if capBytes > math.MaxInt {
		capBytes = minBytes
	}
	return make([]byte, minBytes, capBytes), nil
}

// wrappedError is what wrapError makes of err.
type wrappedError struct {
	text string
	err  error
}

func (e *wrappedError) Error() string { return e.text }
func (e *wrappedError) Unwrap() error { return e.err }

// wrapError is fmt.Errorf(text+": %w", err) without the package fmt. It asks err
// for its text at once: that of a caller's error may come from memory that is
// unmapped later. Like fmt, it takes <nil> for the text of a nil pointer whose
// Error method panics; it does so for every error whose method does.
func wrapError(text string, err error) (wrapped error) {
	defer func() {
		if recover() != nil {
			wrapped = &wrappedError{text + ": <nil>", err}
		}
	}()
	return &wrappedError{text + ": " + err.Error(), err}
}
