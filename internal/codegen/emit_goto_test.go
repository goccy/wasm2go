package codegen

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/token"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/ssa"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// flowGraph is a control flow graph: the successors of each block, of which it
// takes the one that its state selects.
type flowGraph [][]int

// randomFlowGraph returns a graph with up to n blocks, all of them reachable,
// that need not be reducible.
func randomFlowGraph(r *rand.Rand, n int) flowGraph {
	all := make(flowGraph, n)
	for b := range all {
		switch succs := r.Perm(n); r.Intn(8) {
		case 0:
			all[b] = succs[:min(n, 3+r.Intn(4))]
		case 1, 2:
			all[b] = succs[:1]
		default:
			all[b] = succs[:min(n, 2)]
		}
		// Mostly near and ahead, as in a program.
		for i := range all[b] {
			if to := b + 1 + r.Intn(3); r.Intn(4) != 0 && to < n && !slices.Contains(all[b], to) {
				all[b][i] = to
			}
		}
	}
	number := map[int]int{0: 0}
	order := []int{0}
	for i := 0; i < len(order); i++ {
		for _, to := range all[order[i]] {
			if _, ok := number[to]; !ok {
				number[to] = len(order)
				order = append(order, to)
			}
		}
	}
	g := make(flowGraph, len(order))
	for i, b := range order {
		for _, to := range all[b] {
			g[i] = append(g[i], number[to])
		}
	}
	return g
}

// run returns the state after the given number of blocks.
func (g flowGraph) run(state, steps int32) int32 {
	for b := 0; ; {
		state = state*31 + int32(b)
		if steps--; steps == 0 {
			return state
		}
		// The last successor is the default of the switch, or the else edge.
		next := int(uint32(state) >> 3 & 7)
		if len(g[b]) == 2 {
			next &= 1
		}
		b = g[b][min(next, len(g[b])-1)]
	}
}

// ssaFunc returns the function that does what run does.
func (g flowGraph) ssaFunc(name string) *ssa.Func {
	sig := ssa.FuncSig{Params: []ssa.Type{ssa.TypeI32, ssa.TypeI32}, Results: []ssa.Type{ssa.TypeI32}}
	fb := ssa.NewFuncBuilder(name, sig)
	entry, exit := fb.NewBlock(ssa.BlockPlain), fb.NewBlock(ssa.BlockRet)
	fb.SetEntry(entry)
	heads := make([]*ssa.Block, len(g))
	for b := range g {
		heads[b] = fb.NewBlock(ssa.BlockIf)
	}
	type values struct{ state, steps *ssa.Value }
	phis := make([]values, len(g))
	incoming := map[*ssa.Block][]values{}
	fb.SetCurrent(entry)
	incoming[heads[0]] = []values{{fb.Param(0, ssa.TypeI32), fb.Param(1, ssa.TypeI32)}}
	fb.LinkPlain(heads[0])
	for b, succs := range g {
		fb.SetCurrent(heads[b])
		phis[b] = values{fb.NewValue(ssa.OpPhi, ssa.TypeI32), fb.NewValue(ssa.OpPhi, ssa.TypeI32)}
		now := values{
			fb.NewValue(ssa.OpAdd32, ssa.TypeI32, fb.NewValue(ssa.OpMul32, ssa.TypeI32, phis[b].state, fb.Const32(31)), fb.Const32(int32(b))),
			fb.NewValue(ssa.OpAdd32, ssa.TypeI32, phis[b].steps, fb.Const32(-1)),
		}
		end := fb.NewBlock(ssa.BlockPlain)
		fb.LinkIf(fb.NewValue(ssa.OpEq32, ssa.TypeI32, now.steps, fb.Const32(0)), exit, end)
		incoming[exit] = append(incoming[exit], now)
		fb.SetCurrent(end)
		if len(succs) > 1 {
			end.Control = fb.NewValue(ssa.OpAnd32, ssa.TypeI32,
				fb.NewValue(ssa.OpShrU32, ssa.TypeI32, now.state, fb.Const32(3)), fb.Const32(7))
		}
		switch len(succs) {
		case 1:
		case 2:
			end.Kind = ssa.BlockIf
			end.Control = fb.NewValue(ssa.OpEq32, ssa.TypeI32,
				fb.NewValue(ssa.OpAnd32, ssa.TypeI32, end.Control, fb.Const32(1)), fb.Const32(0))
		default:
			end.Kind = ssa.BlockBrTable
			end.TableDefault = len(succs) - 1
			end.TableCases = make([][]int32, len(succs))
			for i := range succs[1:] {
				end.TableCases[i] = []int32{int32(i)}
			}
		}
		for _, to := range succs {
			ssa.AddEdge(end, heads[to])
			incoming[heads[to]] = append(incoming[heads[to]], now)
		}
	}
	for b, head := range heads {
		for _, in := range incoming[head] {
			phis[b].state.Args = append(phis[b].state.Args, in.state)
			phis[b].steps.Args = append(phis[b].steps.Args, in.steps)
		}
	}
	fb.SetCurrent(exit)
	result := fb.NewValue(ssa.OpPhi, ssa.TypeI32)
	for _, in := range incoming[exit] {
		result.Args = append(result.Args, in.state)
	}
	fb.FinishRet(result)
	return fb.Func()
}

func funcBodyText(t *testing.T, f *ssa.Func) (*ast.BlockStmt, string) {
	t.Helper()
	if err := ssa.Verify(f); err != nil {
		t.Fatal(err)
	}
	body, err := emitSSAFuncBody(f)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := format.Node(&buf, token.NewFileSet(), body); err != nil {
		t.Fatal(err)
	}
	return body, buf.String()
}

// TestGotoForm pins where the blocks go.
func TestGotoForm(t *testing.T) {
	for _, c := range []struct {
		name  string
		graph flowGraph
		want  string
	}{
		{"a small arm, a loop in a case and what the cases join in", flowGraph{{1, 2, 3}, {4}, {2, 4}, {4}, {0}}, `{
	var v3, v4, v10 int32
	v3 = l0
	v4 = l1
L2:
	v3 = v3*31 + 0
	v10 = v4 + -1
	if v10 == 0 {
		goto L1
	}
	switch int32(uint32(v3)>>3) & 7 {
	case 0:
		v3 = v3*31 + 1
		v10 = v10 + -1
		if v10 == 0 {
			goto L1
		}
		goto L6
	case 1:
		goto L4
	}
	v3 = v3*31 + 3
	v10 = v10 + -1
	if v10 == 0 {
		goto L1
	}
	goto L6
L4:
	v3 = v3*31 + 2
	v10 = v10 + -1
	if v10 == 0 {
		goto L1
	}
	if int32(uint32(v3)>>3)&7&1 == 0 {
		goto L4
	}
L6:
	v3 = v3*31 + 4
	v4 = v10 + -1
	if v4 != 0 {
		goto L2
	}
L1:
	return v3
}`},
		{"an arm that is too large", flowGraph{{1, 2}, {3}, {6}, {4}, {5}, {6}, {0, 2}}, `{
	var v3, v4, v28, v38, v48, v58 int32
	v3 = l0
	v4 = l1
L2:
	v3 = v3*31 + 0
	v4 = v4 + -1
	if v4 == 0 {
		goto L1
	}
	if int32(uint32(v3)>>3)&7&1 == 0 {
		goto L3
	}
	goto L4
L8:
	v3 = v3*31 + 6
	v4 = v38 + -1
	if v4 == 0 {
		goto L1
	}
	if int32(uint32(v3)>>3)&7&1 == 0 {
		goto L2
	}
L4:
	v3 = v3*31 + 2
	v38 = v4 + -1
	if v38 != 0 {
		goto L8
	}
L1:
	return v3
L3:
	v3 = v3*31 + 1
	v28 = v4 + -1
	if v28 == 0 {
		goto L1
	}
	v3 = v3*31 + 3
	v48 = v28 + -1
	if v48 == 0 {
		goto L1
	}
	v3 = v3*31 + 4
	v58 = v48 + -1
	if v58 == 0 {
		goto L1
	}
	v3 = v3*31 + 5
	v38 = v58 + -1
	if v38 == 0 {
		goto L1
	}
	goto L8
}`},
	} {
		if _, got := funcBodyText(t, c.graph.ssaFunc("f")); got != c.want {
			t.Errorf("%s: got\n%s\nwant\n%s", c.name, got, c.want)
		}
	}
}

// TestGotoFormIsNotDeep requires that blocks of which each is in an arm of the
// one before are not nested into each other without limit: go/parser refuses
// more than 1000 scopes.
func TestGotoFormIsNotDeep(t *testing.T) {
	g := make(flowGraph, 1200)
	for b := range g {
		g[b] = []int{(b + 1) % len(g), 0}
	}
	body, _ := funcBodyText(t, g.ssaFunc("f"))
	depth, deepest := 0, 0
	var up []ast.Node
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			if _, ok := up[len(up)-1].(*ast.BlockStmt); ok {
				depth--
			}
			up = up[:len(up)-1]
			return true
		}
		up = append(up, n)
		if _, ok := n.(*ast.BlockStmt); ok {
			depth++
			deepest = max(deepest, depth)
		}
		return true
	})
	if deepest > 16 {
		t.Errorf("blocks are nested %d deep", deepest)
	}
}

// TestGotoFormOfCopies requires that a block that passes many values on is not
// in the arm it is entered from, where each of the copies takes a tab more.
func TestGotoFormOfCopies(t *testing.T) {
	const locals, cases = 16, 4
	var wat strings.Builder
	wat.WriteString(`(module (memory 1) (func (export "f") (param $pc i32) (result i32) (local $op i32)`)
	for i := range locals {
		fmt.Fprintf(&wat, " (local $r%d i32)", i)
	}
	wat.WriteString(` (block $exit (block $bad (loop $top
  (local.set $op (i32.load (local.get $pc)))
  (local.set $pc (i32.add (local.get $pc) (i32.const 4)))
  (br_if $exit (i32.eq (local.get $op) (i32.const 99)))
  (block $b3 (block $b2 (block $b1 (block $b0 (br_table $b0 $b1 $b2 $b3 $bad (local.get $op))`)
	for c := range cases {
		wat.WriteString(")\n ")
		for i := locals - 1; i > 0; i-- {
			fmt.Fprintf(&wat, " (local.set $r%d (local.get $r%d))", i, i-1)
		}
		fmt.Fprintf(&wat, " (local.set $r0 (i32.add (local.get $r1) (i32.const %d))) (br $top)", c)
	}
	fmt.Fprintf(&wat, ")) (return (i32.const -1))) (local.get $r%d)))", locals-1)
	mod, err := wasm.Parse(bytes.NewReader(testfixture.WasmOf(t, wat.String())))
	if err != nil {
		t.Fatal(err)
	}
	res, err := Translate(io.Discard, mod, Options{Package: "p", OutputImportPath: "gentest/p"})
	if err != nil {
		t.Fatal(err)
	}
	src := res.Files["p_pure.go"]
	if n := bytes.Count(src, []byte(":\n\t\tgoto ")); n != cases {
		t.Errorf("%d cases only jump, not %d, in\n%s", n, cases, src)
	}
}

// TestGotoFormOfRandomGraphs runs functions with random control flow.
func TestGotoFormOfRandomGraphs(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the generated Go")
	}
	t.Parallel()
	r := rand.New(rand.NewSource(1))
	var src, calls strings.Builder
	var want []string
	for i := range 300 {
		g := randomFlowGraph(r, 2+r.Intn(30))
		_, body := funcBodyText(t, g.ssaFunc("f"))
		fmt.Fprintf(&src, "func f%d(l0, l1 int32) int32 %s\n\n", i, body)
		for _, steps := range []int32{1, 7, 100, 1000} {
			fmt.Fprintf(&calls, "\tfmt.Println(f%d(%d, %d))\n", i, i, steps)
			want = append(want, fmt.Sprint(g.run(int32(i), steps)))
		}
	}
	dir := t.TempDir()
	for name, data := range map[string]string{
		"go.mod":  "module gentest\n\ngo 1.25.0\n",
		"main.go": "package main\n\nimport \"fmt\"\n\n" + src.String() + "func main() {\n" + calls.String() + "}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("go", "run", ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%.2000s", err, out)
	}
	got := strings.Fields(string(out))
	if len(got) != len(want) {
		t.Fatalf("got %d results, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("result %d of function f%d: got %s, want %s", i%4, i/4, got[i], want[i])
		}
	}
}
