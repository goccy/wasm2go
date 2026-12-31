package wasm

import (
	"errors"
	"fmt"
	"io"
	"unicode/utf8"
)

var (
	errLEB128Overflow  = errors.New("wasm: LEB128 integer overflow")
	errLEB128Truncated = errors.New("wasm: LEB128 integer truncated")
)

// byteReader reads the contents of a section.
type byteReader interface {
	io.Reader
	io.ByteReader
	Len() int // the number of the bytes that are left
}

func readU32(r io.ByteReader) (uint32, error) {
	v, err := readU64(r)
	if err != nil {
		return 0, err
	}
	if v > 0xffffffff {
		return 0, errLEB128Overflow
	}
	return uint32(v), nil
}

func readU64(r io.ByteReader) (uint64, error) {
	var result uint64
	var shift uint
	for i := 0; i < 10; i++ {
		b, err := r.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return 0, errLEB128Truncated
			}
			return 0, err
		}
		if shift >= 64 {
			return 0, errLEB128Overflow
		}
		result |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			if i == 9 && b > 1 {
				return 0, errLEB128Overflow
			}
			return result, nil
		}
		shift += 7
	}
	return 0, errLEB128Overflow
}

func readS32(r io.ByteReader) (int32, error) {
	v, err := readS64Bits(r, 32)
	if err != nil {
		return 0, err
	}
	return int32(v), nil
}

func readS64(r io.ByteReader) (int64, error) {
	return readS64Bits(r, 64)
}

// readS64Bits decodes a signed LEB128 of at most `bits` bits. The
// `bits` argument is the declared spec width (32 for an i32, 64 for
// an i64). Payload bits beyond bit (bits-1) must be a clean sign-
// extension of bit (bits-1) per "Integers: numerical formats" in the
// wasm binary spec; any other pattern is reported as overflow rather
// than silently truncated. The 10-byte iteration cap matches the
// maximum legal LEB128 length for a 64-bit value, so a malformed
// input can never loop us indefinitely.
//
// The bit-width validation must inspect the assembled `result` AFTER
// the current byte's 7-bit payload has been OR'd in, because the bit
// that determines the sign-extension (bit `bits-1`) may live inside
// the very byte we are about to validate. Checking before the OR
// rejects legitimate encodings such as `0xff 0xff 0xff 0xff 0x7f`
// (SLEB128 for -1 as i32) — bit 31 of the value is in this last byte.
func readS64Bits(r io.ByteReader, bits uint) (int64, error) {
	var result int64
	var shift uint
	var b byte
	for i := 0; i < 10; i++ {
		var err error
		b, err = r.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return 0, errLEB128Truncated
			}
			return 0, err
		}
		// OR this byte's payload into the assembled result first so
		// the sign-extension check below sees the final value of bit
		// (bits-1).
		result |= int64(b&0x7f) << shift
		// Once we have at least one bit's worth of payload beyond bit
		// (bits-1) in this byte, every payload bit at-or-above bit
		// (bits-1) must equal the sign-extension of the assembled
		// value's high bit.
		if shift+7 > bits {
			// signByte = 0x00 for a non-negative value-so-far,
			// 0x7f for a negative one.
			signBit := (result >> (bits - 1)) & 1
			var signByte byte
			if signBit != 0 {
				signByte = 0x7f
			}
			// mask = bits in this byte's payload at-or-above bit
			// (bits-1) of the assembled value — those are the bits
			// that must equal the sign-extension of the value's
			// high bit. (Strictly: bit `bits-1` itself lies in this
			// byte at position `bits-1-shift` and lower-position
			// bits of the payload contribute to the value while
			// higher-position bits must be a clean sign extension.
			// The bit at position `bits-1-shift` belongs to the
			// value, so legalInThisByte is `bits-shift`.)
			legalInThisByte := uint(0)
			if shift < bits {
				legalInThisByte = bits - shift
			}
			mask := byte(0x7f) &^ byte((1<<legalInThisByte)-1)
			if b&mask != signByte&mask {
				return 0, errLEB128Overflow
			}
		}
		shift += 7
		if b&0x80 == 0 {
			if shift < 64 && (b&0x40) != 0 {
				result |= -1 << shift
			}
			return result, nil
		}
	}
	return 0, errLEB128Overflow
}

// readCount reads the number of the elements of a vector. As each of them takes
// a byte at least, one that is above the number of the bytes left is an error,
// before anything of that length is allocated.
func readCount(r byteReader) (uint32, error) {
	n, err := readU32(r)
	if left := r.Len(); err == nil && int64(n) > int64(left) {
		err = fmt.Errorf("a vector of %d elements in %d bytes: %w", n, left, io.ErrUnexpectedEOF)
	}
	return n, err
}

func readByteVec(r byteReader) ([]byte, error) {
	n, err := readCount(r)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func readName(r byteReader) (string, error) {
	b, err := readByteVec(r)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(b) {
		return "", fmt.Errorf("the name %.100q is not UTF-8", b)
	}
	return string(b), nil
}
