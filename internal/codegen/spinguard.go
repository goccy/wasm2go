package codegen

import (
	"slices"

	"github.com/goccy/wasm2go/internal/ssa"
)

// Bare atomic spin loops
//
// A loop that waits on an inline atomic load and makes no call — the
// shape ggml's barrier emits, `while (atomic_load(p) == x) {}` — is
// legal Go after emission and preemptible as such, but the gcasm
// bundler captures the compiled function into a .s TEXT, and the Go
// runtime refuses to async-preempt assembly functions. A goroutine
// spinning inside the captured loop then blocks every stop-the-world:
// if the store it waits for comes from a goroutine the GC already
// parked, the process livelocks with all cores burning. Observed in
// production against llama.cpp's ggml_barrier (intermittent multi-
// minute stalls, GC-timing dependent).
//
// spinGuardHeaders finds the headers of such loops so the emitters can
// prepend one spinRelax(&__spinGuard) call per iteration (see the
// helper's comment for the policy and its measured cost — parity with
// the unguarded loop). The call is the fix: a loop whose body calls a
// //go:noinline function periodically executes ordinary Go code, which
// the runtime can preempt, no matter how the surrounding function is
// lowered.
//
// A loop qualifies when its body
//   - performs an inline atomic load or read-modify-write (the
//     atomicInlineSpecs entries other than stores — sync/atomic
//     intrinsics, a bare LDAR/MOV in machine code, or a helper the Go
//     compiler inlines), and
//   - contains no call that survives to machine code: direct, indirect,
//     and import calls, and the helper-form atomic ops (their //go:noinline
//     helper chain) all count as calls. A read-modify-write helper that
//     stays a call in a function too large to inline into counts as
//     none: the guard it then gets is redundant, not missing.
//     OpHelperCall does NOT count — small pure helpers routinely inline
//     away, and a guard next to a call that then disappears would leave
//     the loop bare again.
//
// Over-approximation is deliberately cheap: a guarded loop that never
// spins long pays one counter increment and a predictable branch per
// iteration.
//
// The returned value per header is the guard MASK: the cold call runs
// when __spinGuard&mask == 0. The interval is derived from the loop
// body's size so the stop-the-world arrival bound is a TIME budget,
// not an iteration count that would stretch with the body: a minimal
// barrier spin (a handful of values) checks every 16384th iteration,
// while an interpreter-style loop carrying hundreds of values per
// iteration checks every few hundred — either way the budget lands in
// the tens-to-low-hundreds of microseconds of spinning.
func spinGuardHeaders(f *ssa.Func) map[ssa.BlockID]int {
	var headers map[ssa.BlockID]int
	for h, body := range loopBodies(f) {
		if loads, calls, _ := scanLoop(body); !loads || calls {
			continue
		}
		bodyValues := 0
		for blk := range body {
			bodyValues += len(blk.Values)
		}
		if headers == nil {
			headers = map[ssa.BlockID]int{}
		}
		headers[h.ID] = spinGuardMask(bodyValues)
	}
	return headers
}

// relaxEndlessLoops puts a call of spinRelax into each loop that no branch
// leaves, as the `loop {}` of a Rust panic handler: Go could not preempt the
// assembly of such a loop either. Without a call Go also drops the loop's stores,
// as nothing reads memory after it, and one past the end of memory would not
// trap. Loops that have a call or a guard stay as they are, and so do all with a
// step budget, which has calls of its own in them. How long the call takes does
// not matter to code that never ends, and assembly of vectors, which has no
// guards, can have it. f has been compacted: a removed phi between others would
// hide those after it.
func relaxEndlessLoops(f *ssa.Func) {
	bodies := loopBodies(f)
	for _, h := range f.Blocks {
		body := bodies[h]
		if loads, calls, exits := scanLoop(body); body == nil || loads || calls || exits {
			continue
		}
		at := slices.IndexFunc(h.Values, func(v *ssa.Value) bool { return v.Op != ssa.OpPhi })
		if at < 0 {
			at = len(h.Values)
		}
		h.NewValueBefore(f, at, ssa.OpHelperCall, ssa.TypeMem, 0, "spinRelax")
	}
}

// loopBodies returns the blocks of each loop of f, by its header.
func loopBodies(f *ssa.Func) map[*ssa.Block]map[*ssa.Block]bool {
	if f == nil || f.Entry == nil {
		return nil
	}
	idom := ssa.Dominators(f)
	dominates := func(a, b *ssa.Block) bool {
		for cur := b; cur != nil; cur = idom[cur.ID] {
			if cur == a {
				return true
			}
			if cur == f.Entry {
				break
			}
		}
		return a == f.Entry
	}

	// Natural loop bodies, merged per header: every back-edge b→h
	// (h dominating b) contributes the blocks that reach b without
	// passing through h.
	bodies := map[*ssa.Block]map[*ssa.Block]bool{}
	for _, b := range f.Blocks {
		for _, e := range b.Succs {
			h := e.Block
			if !dominates(h, b) {
				continue
			}
			body := bodies[h]
			if body == nil {
				body = map[*ssa.Block]bool{h: true}
				bodies[h] = body
			}
			stack := []*ssa.Block{b}
			for len(stack) > 0 {
				n := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if body[n] {
					continue
				}
				body[n] = true
				for _, pe := range n.Preds {
					stack = append(stack, pe.Block)
				}
			}
		}
	}
	return bodies
}

// scanLoop reports whether the loop has an inline atomic load, whether it has a
// call that survives to machine code, and whether a branch goes out of it.
func scanLoop(body map[*ssa.Block]bool) (loads, calls, exits bool) {
	for blk := range body {
		for _, e := range blk.Succs {
			exits = exits || !body[e.Block]
		}
		for _, v := range blk.Values {
			switch v.Op {
			case ssa.OpCallDirect, ssa.OpCallIndirect, ssa.OpCallImport:
				calls = true
			case ssa.OpAtomicCall:
				name, _ := v.Aux.(string)
				if spec, ok := atomicInlineSpecs[name]; !ok {
					// Helper-form atomic (wait/notify, sub-word
					// load/store, fence): a real //go:noinline call.
					calls = true
				} else if !spec.isStore {
					// A load, or a read-modify-write, whose
					// helper inlines (and reads the location).
					loads = true
				}
			}
		}
	}
	return loads, calls, exits
}

// Spin-guard interval policy. The single tunable is a stop-the-world
// latency budget expressed in value-iterations: interval × body size
// ≈ spinGuardBudget, i.e. roughly constant TIME between preemption
// points across guests, assuming ~ns-scale SSA values. The clamps keep
// the derivation honest at the extremes: intervals above 2^14 buy
// nothing (the cold call is already <0.1% there), and intervals below
// 2^8 would let the guard itself become a per-iteration cost on very
// large bodies (which already reach the budget in few iterations).
const (
	spinGuardBudget      = 1 << 18
	spinGuardMinInterval = 1 << 8
	spinGuardMaxInterval = 1 << 14
)

// spinGuardMask derives a power-of-two guard interval from the loop
// body size and returns interval-1, the literal the emitters test the
// counter against.
func spinGuardMask(bodyValues int) int {
	if bodyValues < 1 {
		bodyValues = 1
	}
	interval := spinGuardMaxInterval
	for interval > spinGuardMinInterval && interval*bodyValues > spinGuardBudget {
		interval >>= 1
	}
	return interval - 1
}
