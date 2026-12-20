package helpers

// The bounds of a linear memory's reservation, which the codegen emits as
// constants of each generated package (linearmem_limit.go, see
// appendLinearMemoryFiles): these stand in for them so that the helpers
// compile and test on their own. The codegen never embeds this file.
const (
	// linearMemoryLimit is the most bytes the linear memory may grow to:
	// 4 GiB for a wasm32 memory, the translator's limit for a memory64.
	linearMemoryLimit uint64 = 1 << 32
	// linearMemoryGuard is how far a reservation runs past the limit: as
	// far as a u32 static offset plus the widest access reaches.
	linearMemoryGuard uint64 = 1<<32 + 1<<16
	// linearMemoryInstanceLimit reports whether each instance's memory has
	// a limit of its own, its maxMem (Options.Memory64InstanceLimit).
	linearMemoryInstanceLimit = false
)
