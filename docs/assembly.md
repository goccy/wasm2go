# Rules for assembly

For those who change wasm2go: when the assembly of a module may be written by
wasm2go itself, and when it may not. What the generated assembly is, and which
hosts use it, is under [Assembly bodies](large-modules.md#assembly-bodies).

## One backend

The assembly of a function comes from the Go compiler: `internal/gcasm` compiles
the generated Go and rewrites the compiler's output. That is the only backend.

- No other one is written, neither beside it nor in its place. That means
  anything that makes the bodies of functions in general: an instruction
  selector, a register allocator, an emitter.
- `internal/vecasm` is the one exception. It writes the functions that compute
  with vectors, as Go has no vector type. It is not extended to other functions.

Code without vectors becomes faster through what the Go compiler gets: the
generated Go, the helpers, the passes over the SSA form.

## Assembly for a single operation

Go itself has assembly that makes some operations faster, for example in
`internal/bytealg`, `math/big` and the SHA-256 of `crypto/sha256`. wasm2go may
have such assembly, too, if it is of the same kind: one operation with a clear
meaning, for which assembly is clearly better than Go.

Each piece needs the maintainer's approval **before** it is written. The approval
of one is not the approval of another. To ask for it, show:

- the operation, and the best version in Go with the reason why it is not enough;
- what that version costs, measured on `arm64` and on `amd64` in a program where
  the operation matters, and what assembly is expected to save; the assembly is
  measured the same way before it is merged;
- how the operation is found in a module: by its structure, for every module that
  has it, and not by a shape that one program happens to have.

The version in Go stays. It is what `-pure` and the other targets run, and tests
compare the results of the two.
