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

type byteReader interface {
	io.Reader
	io.ByteReader
}

func readU32(r io.ByteReader) (uint32, error) {
	v, err := readUnsigned(r, 32)
	return uint32(v), err
}

func readU64(r io.ByteReader) (uint64, error) {
	return readUnsigned(r, 64)
}

func readS32(r io.ByteReader) (int32, error) {
	v, err := readSigned(r, 32)
	return int32(v), err
}

func readS64(r io.ByteReader) (int64, error) {
	return readSigned(r, 64)
}

// readUnsigned decodes an unsigned LEB128 integer of the given bits. In the
// last byte that such an integer can have, the bits past them must be 0, the
// one that says that another byte follows too.
func readUnsigned(r io.ByteReader, bits uint) (uint64, error) {
	var v uint64
	for shift := uint(0); ; shift += 7 {
		b, err := readLEB128Byte(r)
		if err != nil {
			return 0, err
		}
		if left := bits - shift; left <= 7 && b>>left != 0 {
			return 0, errLEB128Overflow
		}
		v |= uint64(b&0x7f) << shift
		if b < 0x80 {
			return v, nil
		}
	}
}

// readSigned decodes a signed LEB128 integer of the given bits. In the last
// byte that such an integer can have, the bits past them must be copies of its
// sign, and no other byte may follow.
func readSigned(r io.ByteReader, bits uint) (int64, error) {
	var v int64
	for shift := uint(0); ; shift += 7 {
		b, err := readLEB128Byte(r)
		if err != nil {
			return 0, err
		}
		digit := int8(b<<1) >> 1 // the 7 bits, with a sign
		if left := bits - shift; left <= 7 {
			if sign := digit >> (left - 1); b >= 0x80 || sign != 0 && sign != -1 {
				return 0, errLEB128Overflow
			}
		}
		if b < 0x80 {
			return v | int64(digit)<<shift, nil
		}
		v |= int64(b&0x7f) << shift
	}
}

func readLEB128Byte(r io.ByteReader) (byte, error) {
	b, err := r.ReadByte()
	if errors.Is(err, io.EOF) {
		err = errLEB128Truncated
	}
	return b, err
}

// readByteVecCap is the safety cap on raw byte-vector lengths read
// from a wasm input. Matches the parser-side maxSectionPayload —
// nothing in any single section payload can plausibly exceed it,
// but a malformed LEB128 could otherwise demand a multi-gigabyte
// allocation before io.ReadFull truncates.
const readByteVecCap = 1 << 28

func readByteVec(r byteReader) ([]byte, error) {
	n, err := readU32(r)
	if err != nil {
		return nil, err
	}
	if n > readByteVecCap {
		return nil, fmt.Errorf("wasm: byte vector length %d exceeds %d-byte safety cap", n, readByteVecCap)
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
