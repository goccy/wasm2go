package gcasm

// Scalar-chain preamble for fused-region splices, arm64.
//
// Scalar-class nodes (see internal/simdfuse: the scale-lookup
// vocabulary) are always scheduled as a prefix of the node list and
// evaluated here BEFORE any vector body runs: the low vector
// registers v0..v3 and the memory-preamble GPR scratch R24..R26 are
// still free, so chains run entirely in registers and each float32
// terminal lands in its home register (v15 downward, after the leaf
// float arguments), where the splat nodes broadcast from. All i32
// arithmetic uses W-form instructions, which zero-extend into the
// upper half — exactly the u32 wrap of the wasm ops this vocabulary
// lowers, and what the register-indexed addressing modes need.

import (
	"fmt"
	"strings"

	"github.com/goccy/wasm2go/internal/simdfuse"
)

type a64ScalarPre struct {
	b         *strings.Builder
	tree      *simdfuse.Tree
	scalarReg func(simdfuse.Arg) string
	uses      []int
	freeGpr   []string
	freeFpr   []int
	gprOf     map[int]string // ClassI32 node -> GPR holding its value
	fprOf     map[int]int    // ClassF32 node -> scratch V (value in lane 0)
}

// newA64ScalarChain builds the inline scalar-chain evaluator. Chains
// are glued immediately before their vector consumer by the scheduler
// and evaluate mid-region: F0/X0 may carry a chained v128 value, so
// scratch is F1..F3 plus the memory-preamble GPRs (dead between node
// bodies) without R27, which Go's assembler takes for a large constant of
// an addition. Terminals stay in their scratch FPR; the consumer splat
// broadcasts from lane 0 and releases it.
func newA64ScalarChain(b *strings.Builder, tree *simdfuse.Tree,
	scalarReg func(simdfuse.Arg) string, uses []int) *a64ScalarPre {
	p := &a64ScalarPre{
		b: b, tree: tree, scalarReg: scalarReg, uses: uses,
		freeGpr: []string{"R26", "R25", "R24"},
		freeFpr: []int{3, 2, 1},
		gprOf:   map[int]string{},
		fprOf:   map[int]int{},
	}
	return p
}

// emitNode evaluates one scalar node in place.
func (p *a64ScalarPre) emitNode(i int, n *simdfuse.Node) error {
	return p.emit(i, n)
}

// takeSplatSource consumes a ClassF32 node feeding a splat and returns
// its register, freeing the scratch slot.
func (p *a64ScalarPre) takeSplatSource(idx int) (int, error) {
	f, ok := p.fprOf[idx]
	if !ok {
		return 0, fmt.Errorf("fused splice %s: splat source n%d not in a register", p.tree.Name, idx)
	}
	// The vector walk's placement loop already decremented this use;
	// free the scratch slot on death.
	if p.uses[idx] == 0 {
		delete(p.fprOf, idx)
		p.freeFpr = append(p.freeFpr, f)
	}
	return f, nil
}

func (p *a64ScalarPre) allocGpr() (string, error) {
	if len(p.freeGpr) == 0 {
		return "", fmt.Errorf("fused splice %s: %w: scalar GPR scratch exhausted", p.tree.Name, errFusedCapacity)
	}
	r := p.freeGpr[len(p.freeGpr)-1]
	p.freeGpr = p.freeGpr[:len(p.freeGpr)-1]
	return r, nil
}

func (p *a64ScalarPre) allocFpr() (int, error) {
	if len(p.freeFpr) == 0 {
		return 0, fmt.Errorf("fused splice %s: %w: scalar FPR scratch exhausted", p.tree.Name, errFusedCapacity)
	}
	f := p.freeFpr[len(p.freeFpr)-1]
	p.freeFpr = p.freeFpr[:len(p.freeFpr)-1]
	return f, nil
}

// takeAddrSource hands a chain-computed ADDRESS terminal to a memory
// emitter: the GPR analog of takeSplatSource. The vector walk's
// placement loop already decremented the use, so this only frees the
// scratch slot on death — the caller copies the value into the
// address register before any clobbering.
func (p *a64ScalarPre) takeAddrSource(idx int) (string, error) {
	g, ok := p.gprOf[idx]
	if !ok {
		return "", fmt.Errorf("fused splice %s: address source n%d not in a register", p.tree.Name, idx)
	}
	if p.uses[idx] == 0 {
		delete(p.gprOf, idx)
		p.freeGpr = append(p.freeGpr, g)
	}
	return g, nil
}

// takeGpr consumes an i32 operand and returns a GPR the caller may
// CLOBBER: the operand's own register when this was its last use, a
// fresh copy otherwise.
func (p *a64ScalarPre) takeGpr(a simdfuse.Arg) (string, error) {
	switch a.Kind {
	case simdfuse.ArgNode:
		src, ok := p.gprOf[a.Index]
		if !ok {
			return "", fmt.Errorf("fused splice %s: scalar operand n%d not in a register", p.tree.Name, a.Index)
		}
		p.uses[a.Index]--
		if p.uses[a.Index] == 0 {
			delete(p.gprOf, a.Index)
			return src, nil
		}
		r, err := p.allocGpr()
		if err != nil {
			return "", err
		}
		if p.tree.Addr64 {
			fmt.Fprintf(p.b, "\tMOVD %s, %s\n", src, r)
		} else {
			fmt.Fprintf(p.b, "\tMOVWU %s, %s\n", src, r)
		}
		return r, nil
	case simdfuse.ArgScalar:
		r, err := p.allocGpr()
		if err != nil {
			return "", err
		}
		if p.tree.Addr64 {
			fmt.Fprintf(p.b, "\tMOVD %s, %s\n", p.scalarReg(a), r)
		} else {
			fmt.Fprintf(p.b, "\tMOVWU %s, %s\n", p.scalarReg(a), r)
		}
		return r, nil
	case simdfuse.ArgSum:
		r, err := p.allocGpr()
		if err != nil {
			return "", err
		}
		if p.tree.Addr64 {
			// Full-width move + signed addend (memory64 offsets may be
			// negated struct-field subtractions).
			fmt.Fprintf(p.b, "\tMOVD %s, %s\n", p.scalarReg(a), r)
			switch {
			case a.Const == 0:
			case a.Const > 0 && a.Const < 4096:
				fmt.Fprintf(p.b, "\tADD $%d, %s, %s\n", a.Const, r, r)
			default:
				fmt.Fprintf(p.b, "\tMOVD $%d, R22\n", int64(a.Const))
				fmt.Fprintf(p.b, "\tADD R22, %s, %s\n", r, r)
			}
			return r, nil
		}
		switch {
		case a.Const == 0:
			fmt.Fprintf(p.b, "\tMOVWU %s, %s\n", p.scalarReg(a), r)
		case a.Const > 0 && a.Const < 4096:
			fmt.Fprintf(p.b, "\tADDW $%d, %s, %s\n", a.Const, p.scalarReg(a), r)
		default:
			fmt.Fprintf(p.b, "\tMOVWU %s, %s\n", p.scalarReg(a), r)
			fmt.Fprintf(p.b, "\tMOVD $%d, R22\n", int64(uint32(a.Const)))
			fmt.Fprintf(p.b, "\tADDW R22, %s, %s\n", r, r)
		}
		return r, nil
	case simdfuse.ArgConst:
		r, err := p.allocGpr()
		if err != nil {
			return "", err
		}
		if p.tree.Addr64 {
			fmt.Fprintf(p.b, "\tMOVD $%d, %s\n", int64(a.Const), r)
		} else {
			fmt.Fprintf(p.b, "\tMOVD $%d, %s\n", int64(uint32(a.Const)), r)
		}
		return r, nil
	}
	return "", fmt.Errorf("fused splice %s: bad scalar operand kind", p.tree.Name)
}

// takeFpr is takeGpr for f32 operands.
func (p *a64ScalarPre) takeFpr(a simdfuse.Arg) (int, error) {
	if a.Kind != simdfuse.ArgNode {
		return 0, fmt.Errorf("fused splice %s: f32 operand must be a node", p.tree.Name)
	}
	src, ok := p.fprOf[a.Index]
	if !ok {
		return 0, fmt.Errorf("fused splice %s: f32 operand n%d not in a register", p.tree.Name, a.Index)
	}
	p.uses[a.Index]--
	if p.uses[a.Index] == 0 {
		delete(p.fprOf, a.Index)
		return src, nil
	}
	f, err := p.allocFpr()
	if err != nil {
		return 0, err
	}
	fmt.Fprintf(p.b, "\tFMOVS F%d, F%d\n", src, f)
	return f, nil
}

// takeLoad consumes the operands of a load and returns the memory operand and
// a GPR the caller may clobber with the load. The offsets go to the memory
// base, at 64 bits, where they do not wrap.
func (p *a64ScalarPre) takeLoad(args []simdfuse.Arg) (mem, g string, err error) {
	addr, offs := args[0], args[1:]
	index := ""
	if len(offs) != 0 && addr.Kind == simdfuse.ArgScalar {
		// The parameter itself is the index, which saves the instruction
		// that adding the offset costs.
		g, err = p.allocGpr()
		index = p.scalarReg(addr) + ".UXTW"
	} else {
		g, err = p.takeGpr(addr)
		index = g
	}
	if err != nil {
		return "", "", err
	}
	base, c := "R20", int64(0)
	for _, off := range offs {
		if off.Kind == simdfuse.ArgConst {
			c += int64(uint32(off.Const))
		}
	}
	switch {
	case c == 0:
	case c < 4096:
		fmt.Fprintf(p.b, "\tADD $%d, R20, R22\n", c)
		base = "R22"
	default:
		fmt.Fprintf(p.b, "\tMOVD $%d, R22\n\tADD R20, R22, R22\n", c)
		base = "R22"
	}
	for _, off := range offs {
		if off.Kind != simdfuse.ArgConst {
			fmt.Fprintf(p.b, "\tADD %s.UXTW, %s, R22\n", p.scalarReg(off), base)
			base = "R22"
		}
	}
	return fmt.Sprintf("(%s)(%s)", base, index), g, nil
}

func (p *a64ScalarPre) emit(i int, n *simdfuse.Node) error {
	switch n.Op {
	case "scalar_i32_load16_u":
		mem, g, err := p.takeLoad(n.Args)
		if err != nil {
			return err
		}
		fmt.Fprintf(p.b, "\tMOVHU %s, %s\n", mem, g)
		p.gprOf[i] = g
	case "scalar_i32_shl":
		g, err := p.takeGpr(n.Args[0])
		if err != nil {
			return err
		}
		if p.tree.Addr64 {
			fmt.Fprintf(p.b, "\tLSL $%d, %s, %s\n", uint64(n.Args[1].Const)%64, g, g)
		} else {
			fmt.Fprintf(p.b, "\tLSLW $%d, %s, %s\n", uint32(n.Args[1].Const)%32, g, g)
		}
		p.gprOf[i] = g
	case "scalar_i32_add":
		g, err := p.takeGpr(n.Args[0])
		if err != nil {
			return err
		}
		addOp := "ADDW"
		imm := int64(uint32(n.Args[1].Const))
		if p.tree.Addr64 {
			addOp, imm = "ADD", int64(n.Args[1].Const)
		}
		r := n.Args[1]
		switch r.Kind {
		case simdfuse.ArgConst:
			fmt.Fprintf(p.b, "\t%s $%d, %s, %s\n", addOp, imm, g, g)
		case simdfuse.ArgScalar:
			fmt.Fprintf(p.b, "\t%s %s, %s, %s\n", addOp, p.scalarReg(r), g, g)
		default:
			g2, err := p.takeGpr(r)
			if err != nil {
				return err
			}
			fmt.Fprintf(p.b, "\t%s %s, %s, %s\n", addOp, g2, g, g)
			p.freeGpr = append(p.freeGpr, g2)
		}
		p.gprOf[i] = g
	case "scalar_f32_load":
		mem, g, err := p.takeLoad(n.Args)
		if err != nil {
			return err
		}
		f, err := p.allocFpr()
		if err != nil {
			return err
		}
		fmt.Fprintf(p.b, "\tFMOVS %s, F%d\n", mem, f)
		p.freeGpr = append(p.freeGpr, g)
		p.fprOf[i] = f
	case "scalar_f32_mul":
		fl, err := p.takeFpr(n.Args[0])
		if err != nil {
			return err
		}
		fr, err := p.takeFpr(n.Args[1])
		if err != nil {
			return err
		}
		fmt.Fprintf(p.b, "\tFMULS F%d, F%d, F%d\n", fr, fl, fl)
		p.freeFpr = append(p.freeFpr, fr)
		p.fprOf[i] = fl
	default:
		return fmt.Errorf("fused splice %s: unknown scalar op %q", p.tree.Name, n.Op)
	}
	return nil
}
