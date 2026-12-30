// Package scc finds the cycles of a call graph.
package scc

// Components computes the strongly connected components of a graph of n nodes
// using Tarjan's algorithm. Returns SCCs in REVERSE topological order
// (callees before callers), which is the order in which chunks should be
// packed.
func Components(n uint32, callees [][]uint32) [][]uint32 {
	const unvisited = -1
	indexCounter := 0
	stack := make([]uint32, 0, n)
	onStack := make([]bool, n)
	indices := make([]int, n)
	lowlinks := make([]int, n)
	for i := range indices {
		indices[i] = unvisited
	}
	var sccs [][]uint32

	// Iterative DFS to avoid blowing the Go goroutine stack for huge call
	// graphs (the recursive form of Tarjan trips the runtime's stack growth
	// for graphs in the tens of thousands of nodes).
	type frame struct {
		v    uint32
		i    int
		init bool
	}
	visit := func(start uint32) {
		dfs := []frame{{v: start}}
		for len(dfs) > 0 {
			top := &dfs[len(dfs)-1]
			v := top.v
			if !top.init {
				indices[v] = indexCounter
				lowlinks[v] = indexCounter
				indexCounter++
				stack = append(stack, v)
				onStack[v] = true
				top.init = true
			}
			progressed := false
			for top.i < len(callees[v]) {
				w := callees[v][top.i]
				top.i++
				if indices[w] == unvisited {
					dfs = append(dfs, frame{v: w})
					progressed = true
					break
				}
				if onStack[w] {
					if indices[w] < lowlinks[v] {
						lowlinks[v] = indices[w]
					}
				}
			}
			if progressed {
				continue
			}
			// All successors visited; finalize.
			if lowlinks[v] == indices[v] {
				var scc []uint32
				for {
					w := stack[len(stack)-1]
					stack = stack[:len(stack)-1]
					onStack[w] = false
					scc = append(scc, w)
					if w == v {
						break
					}
				}
				sccs = append(sccs, scc)
			}
			dfs = dfs[:len(dfs)-1]
			if len(dfs) > 0 {
				parent := &dfs[len(dfs)-1]
				if lowlinks[v] < lowlinks[parent.v] {
					lowlinks[parent.v] = lowlinks[v]
				}
			}
		}
	}
	for v := uint32(0); v < n; v++ {
		if indices[v] == unvisited {
			visit(v)
		}
	}
	return sccs
}
