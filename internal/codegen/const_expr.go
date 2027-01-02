package codegen

import (
	"encoding/binary"
	"fmt"
	"go/ast"
	"go/token"
	"math"
	"strings"

	"github.com/goccy/wasm2go/internal/wasm"
)

// evalConstExprI64 evaluates a wasm constant expression that must produce an
// integer value (i32 or i64). Used for data/element segment offsets and
// integer global initializers. An expression that reads a global has no known
// value (see constExpr). The expression bytes include the trailing 0x0b end
// byte.
func evalConstExprI64(expr []byte, m *wasm.Module) (int64, error) {
	if len(expr) == 0 {
		return 0, fmt.Errorf("empty const expr")
	}
	op := expr[0]
	switch op {
	case 0x41: // i32.const
		v, _, err := readSLEB(expr[1:])
		if err != nil {
			return 0, err
		}
		return v, nil
	case 0x42: // i64.const
		v, _, err := readSLEB(expr[1:])
		if err != nil {
			return 0, err
		}
		return v, nil
	}
	return 0, fmt.Errorf("unsupported const-expr opcode 0x%02x", op)
}

var constExprOps = map[byte]token.Token{
	wasm.OpI32Add: token.ADD, wasm.OpI32Sub: token.SUB, wasm.OpI32Mul: token.MUL,
	wasm.OpI64Add: token.ADD, wasm.OpI64Sub: token.SUB, wasm.OpI64Mul: token.MUL,
}

// constExpr returns the value of a constant expression that reads globals (see
// wasm.ReadsGlobal). Each operator that is left in it has an operand that reads
// one, so Go computes with the type of the globals, and wraps.
func (t *translator) constExpr(expr []byte) (ast.Expr, error) {
	var stack []ast.Expr
	r := wasm.NewInstrReader(expr)
	for {
		op, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		switch op {
		case wasm.OpEnd:
			return stack[0], nil
		case wasm.OpGlobalGet:
			idx, err := r.ReadU32()
			if err != nil {
				return nil, err
			}
			stack = append(stack, t.globalRef(idx))
		case wasm.OpI32Const, wasm.OpI64Const:
			v, err := r.ReadS64()
			if err != nil {
				return nil, err
			}
			stack = append(stack, intLitSigned(v))
		default:
			n := len(stack) - 2
			stack = append(stack[:n], &ast.BinaryExpr{X: stack[n], Op: constExprOps[op], Y: stack[n+1]})
		}
	}
}

// evalConstExprV128 evaluates a wasm constant expression that produces a
// vector (v128.const): the opcode 0xfd 0x0c, 16 little-endian bytes and the
// 0x0b end byte.
func evalConstExprV128(expr []byte) (v [2]uint64, err error) {
	if len(expr) != 19 || expr[0] != wasm.OpPrefixFD {
		return v, fmt.Errorf("not a v128.const")
	}
	return [2]uint64{binary.LittleEndian.Uint64(expr[2:]), binary.LittleEndian.Uint64(expr[10:])}, nil
}

// floatNeedsBitsEmission reports whether v cannot be reproduced by a Go
// decimal literal: NaN and ±Inf have no literal syntax, and Go constant
// arithmetic has no negative zero (`float64(-0)` is +0), so -0 must be
// materialized via math.Float{32,64}frombits as well.
func floatNeedsBitsEmission(v float64) bool {
	return math.IsNaN(v) || math.IsInf(v, 0) || (v == 0 && math.Signbit(v))
}

func readSLEB(b []byte) (int64, int, error) {
	var v int64
	var s uint
	var i int
	var by byte
	for i < len(b) {
		by = b[i]
		i++
		v |= int64(by&0x7f) << s
		s += 7
		if by&0x80 == 0 {
			break
		}
		if s > 70 {
			return 0, i, fmt.Errorf("sleb overflow")
		}
	}
	if s < 64 && (by&0x40) != 0 {
		v |= -1 << s
	}
	return v, i, nil
}

// goEscapedBytes returns a Go string-literal representation (double-quoted,
// with \xNN escapes) of the given bytes.
func goEscapedBytes(b []byte) string {
	var sb strings.Builder
	sb.Grow(len(b)*4 + 2)
	sb.WriteByte('"')
	for _, c := range b {
		switch {
		case c == '\\':
			sb.WriteString(`\\`)
		case c == '"':
			sb.WriteString(`\"`)
		case c == '\n':
			sb.WriteString(`\n`)
		case c == '\t':
			sb.WriteString(`\t`)
		case c == '\r':
			sb.WriteString(`\r`)
		case c >= 0x20 && c < 0x7f:
			sb.WriteByte(c)
		default:
			fmt.Fprintf(&sb, `\x%02x`, c)
		}
	}
	sb.WriteByte('"')
	return sb.String()
}
