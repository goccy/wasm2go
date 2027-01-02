package ssa

import (
	"maps"
	"slices"
)

// domtree.go exposes the control-flow analyses the structured-emit
// stage needs: dominators, post-dominators, back-edge / loop-header
// detection, and a reducibility check. All operate on the block CFG
// and are independent of value-level IR.

// Dominators returns the immediate-dominator map for f's CFG, computed
// by the Cooper-Harvey-Kennedy iterative algorithm. idom[Entry] is the
// Entry block itself; every other reachable block maps to its unique
// immediate dominator.
func Dominators(f *Func) map[BlockID]*Block {
	idom, _ := DominatorTree(f)
	return idom
}

// DominatorTree returns the Dominators of f, and its reachable blocks in
// reverse postorder.
func DominatorTree(f *Func) (map[BlockID]*Block, []*Block) {
	return iterativeDom(f.Entry, cfgSuccs, f.Blocks)
}

// cfgSuccs is the plain successor list. Branch-based exception handling
// reaches handlers through real edges, so no virtual edges are needed.
func cfgSuccs(b *Block) []*Block {
	out := make([]*Block, 0, len(b.Succs))
	for _, e := range b.Succs {
		out = append(out, e.Block)
	}
	return out
}

// PostDominators returns the immediate-post-dominator map: idom of the
// reverse CFG rooted at a virtual exit that all Ret / Unreachable
// blocks flow into. A block whose post-dominator is the virtual exit
// maps to nil — it has no real post-dominator inside the function.
func PostDominators(f *Func) map[BlockID]*Block {
	// Virtual exit: a synthetic block all function-exit blocks point
	// to. Build a reverse-edge adjacency where the exit is the root.
	exits := []*Block{}
	for _, b := range f.Blocks {
		if b.Kind == BlockRet || b.Kind == BlockUnreachable || len(b.Succs) == 0 {
			exits = append(exits, b)
		}
	}
	virtual := &Block{ID: -1}
	// preds of a block in the reverse graph = succs in the forward
	// graph; the virtual exit's "succs" (reverse) are the exit blocks.
	revSuccs := func(b *Block) []*Block {
		if b == virtual {
			return exits
		}
		out := make([]*Block, 0, len(b.Preds))
		for _, e := range b.Preds {
			out = append(out, e.Block)
		}
		return out
	}
	all := append([]*Block{virtual}, f.Blocks...)
	idom, _ := iterativeDom(virtual, revSuccs, all)
	// Translate: drop the virtual root; a block whose post-dominator
	// is the virtual exit becomes nil.
	out := make(map[BlockID]*Block, len(f.Blocks))
	for _, b := range f.Blocks {
		d := idom[b.ID]
		if d == nil || d == virtual {
			out[b.ID] = nil
			continue
		}
		out[b.ID] = d
	}
	return out
}

// iterativeDom runs Cooper-Harvey-Kennedy over a CFG defined by `root`
// and a successor function. `all` is every node (used only to size
// maps). Returns the immediate-dominator map and the reachable blocks in
// reverse postorder.
func iterativeDom(root *Block, succs func(*Block) []*Block, all []*Block) (map[BlockID]*Block, []*Block) {
	// Reverse-postorder via iterative DFS.
	seen := map[BlockID]bool{}
	var post []*Block
	type frame struct {
		b  *Block
		ss []*Block
		i  int
	}
	stack := []frame{{root, succs(root), 0}}
	seen[root.ID] = true
	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		if top.i < len(top.ss) {
			s := top.ss[top.i]
			top.i++
			if s != nil && !seen[s.ID] {
				seen[s.ID] = true
				stack = append(stack, frame{s, succs(s), 0})
			}
			continue
		}
		post = append(post, top.b)
		stack = stack[:len(stack)-1]
	}
	rpo := make([]*Block, len(post))
	for i, b := range post {
		rpo[len(post)-1-i] = b
	}
	rpoNum := make(map[BlockID]int, len(rpo))
	for i, b := range rpo {
		rpoNum[b.ID] = i
	}
	// Reverse-edge lookup for the predecessor scan.
	preds := map[BlockID][]*Block{}
	for _, b := range rpo {
		for _, s := range succs(b) {
			if s != nil {
				preds[s.ID] = append(preds[s.ID], b)
			}
		}
	}

	idom := map[BlockID]*Block{root.ID: root}
	intersect := func(a, b *Block) *Block {
		for a != b {
			for rpoNum[a.ID] > rpoNum[b.ID] {
				a = idom[a.ID]
			}
			for rpoNum[b.ID] > rpoNum[a.ID] {
				b = idom[b.ID]
			}
		}
		return a
	}
	for changed := true; changed; {
		changed = false
		for _, b := range rpo {
			if b == root {
				continue
			}
			// From the last one, as intersect goes up from the later of two
			// blocks: from the first, it would go all the way up for each.
			var nd *Block
			for _, p := range slices.Backward(preds[b.ID]) {
				if idom[p.ID] == nil {
					continue
				}
				if nd == nil {
					nd = p
				} else {
					nd = intersect(p, nd)
				}
			}
			if nd != nil && idom[b.ID] != nd {
				idom[b.ID] = nd
				changed = true
			}
		}
	}
	return idom, rpo
}

// Dominance returns a function that reports whether a dominates b: whether
// every way from the entry to b leads through a. Each block dominates itself,
// and an unreachable block has nothing else to do with any block.
func Dominance(f *Func) func(a, b *Block) bool {
	idom, order := DominatorTree(f)
	// In order every block comes after its dominator: from the end, the sizes
	// of the subtrees add up, and from the start, each block gets the numbers
	// from first to next for its subtree, the first of them for itself.
	size := make(map[BlockID]int, len(order))
	for _, b := range slices.Backward(order[1:]) {
		size[b.ID]++
		size[idom[b.ID].ID] += size[b.ID]
	}
	first := map[BlockID]int{f.Entry.ID: 1}
	next := map[BlockID]int{f.Entry.ID: 2}
	for _, b := range order[1:] {
		up := idom[b.ID].ID
		first[b.ID] = next[up]
		next[up] += size[b.ID]
		next[b.ID] = first[b.ID] + 1
	}
	return func(a, b *Block) bool {
		return a == b || first[a.ID] <= first[b.ID] && first[b.ID] < next[a.ID]
	}
}

// BackEdges returns the CFG back-edges: an edge src→dst where dst
// dominates src. In a reducible CFG every cycle has exactly one such
// edge and dst is that loop's header.
func BackEdges(f *Func) [][2]*Block {
	dominates := Dominance(f)
	var edges [][2]*Block
	for _, b := range f.Blocks {
		for _, e := range b.Succs {
			if dominates(e.Block, b) {
				edges = append(edges, [2]*Block{b, e.Block})
			}
		}
	}
	return edges
}

// InnermostLoops returns the header of the loop for each block of the natural
// loops that have no loop in them.
func InnermostLoops(f *Func) map[BlockID]*Block {
	idom, order := DominatorTree(f)
	index := make(map[BlockID]int, len(order))
	for i, b := range order {
		index[b.ID] = i
	}
	headers := map[BlockID]*Block{}
	outer := map[*Block]bool{}
	// The header of an inner loop comes after that of the loop around it.
	for i, h := range slices.Backward(order) {
		var work []*Block
		for _, e := range h.Preds {
			d := e.Block
			for index[d.ID] > i {
				d = idom[d.ID]
			}
			if d == h {
				work = append(work, e.Block)
			}
		}
		if len(work) > 0 {
			headers[h.ID] = h
		}
		for len(work) > 0 {
			b := work[len(work)-1]
			work = work[:len(work)-1]
			switch headers[b.ID] {
			case h:
			case nil:
				headers[b.ID] = h
				for _, e := range b.Preds {
					if idom[e.Block.ID] != nil { // reachable
						work = append(work, e.Block)
					}
				}
			default:
				outer[h] = true
			}
		}
	}
	maps.DeleteFunc(headers, func(_ BlockID, h *Block) bool { return outer[h] })
	return headers
}

// IsReducible reports whether f's CFG is reducible — every retreating
// edge (an edge to an ancestor in the DFS tree) is a back-edge (target
// dominates source). Structured-control wasm always lowers to a
// reducible CFG; an irreducible result would signal a lowering bug.
func IsReducible(f *Func) bool {
	dominates := Dominance(f)
	// DFS; classify edges. A retreating edge whose target does not
	// dominate its source means irreducibility.
	const (
		white = 0
		gray  = 1
		black = 2
	)
	color := map[BlockID]int{}
	reducible := true
	var dfs func(b *Block)
	dfs = func(b *Block) {
		color[b.ID] = gray
		for _, e := range b.Succs {
			s := e.Block
			switch color[s.ID] {
			case white:
				dfs(s)
			case gray:
				// retreating edge — must be a back-edge
				if !dominates(s, b) {
					reducible = false
				}
			}
		}
		color[b.ID] = black
	}
	if f.Entry != nil {
		dfs(f.Entry)
	}
	return reducible
}
