package transpile_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/transpile"
)

// TestHostAgentsShareAMemory runs two instances of cg_host_agents.wasm on
// one shared memory, which the host joins (JoinAgent), with each backend
// and in the single-package and the multi-package layouts:
//
//   - with -memory64-instance-limit the shared memory reserves what the
//     instance asks for, not the module's maximum, and grows no further;
//   - each instance keeps its own globals;
//   - the memory.atomic.notify of one ends the memory.atomic.wait of the
//     other, an agent's notify ends the host's wait (WaitNotify), which it
//     can also take back, and the host's notify (Notify) ends an agent's;
//   - an atomic store of a byte by one instance never undoes another's
//     store of the next byte of the same word;
//   - the joined instance's ReleaseMemory leaves the first's memory alone,
//     and EndAgents ends an agent's wait with the end given.
func TestHostAgentsShareAMemory(t *testing.T) {
	t.Parallel()
	const want = `reservation 196608
grow -1 2
globals 1 2
wait 0
host woken true
host withdrawn false
host withdrawn again false
host notify 0
lost 0
pages after the joined release 3
ended stopped`
	for _, layout := range []string{"single", "multi"} {
		for _, backend := range []string{"pure", "asm"} {
			t.Run(layout+"/"+backend, func(t *testing.T) {
				// p names the main package's API, b the base's (the
				// helpers, the Module type and the WASI host).
				threshold, p, b := 1<<30, "pkg.", "pkg."
				call := func(m, name string, args ...string) string {
					return m + "." + name + "(" + strings.Join(args, ", ") + ")"
				}
				imports := "\t\"m64test/pkg\"\n"
				if layout == "multi" {
					threshold, b = 0, "base."
					call = func(m, name string, args ...string) string {
						return "pkg." + name + "(" + strings.Join(append([]string{m}, args...), ", ") + ")"
					}
					imports += "\t\"m64test/pkg/base\"\n"
				}
				r := strings.NewReplacer("P.", p, "B.", b)
				body := r.Replace(`	w := B.NewWASI(B.WASIConfig{})
	a := P.NewWithWASIReserve(w, 3*65536)
	fmt.Println("reservation", len(` + call("a", "Memory") + `))
	fmt.Println("grow", ` + call("a", "GrowMemory", "2") + `, ` + call("a", "GrowMemory", "1") + `)
	b := P.NewWithMemory(w, ` + call("a", "Memory") + `, uint64(` + call("a", "GrowMemory", "0") + `)*65536)
	B.JoinAgent(a, b)

	` + call("a", "SetG", "1") + `
	` + call("b", "SetG", "2") + `
	fmt.Println("globals", ` + call("a", "GetG") + `, ` + call("b", "GetG") + `)

	done := make(chan int32)
	go func() { done <- ` + call("b", "Wait32", "0", "0", "-1") + ` }()
	for ` + call("a", "Notify", "0", "1") + ` == 0 {
		runtime.Gosched()
	}
	fmt.Println("wait", <-done)

	notified, withdraw := B.WaitNotify(a, 64)
	if n := ` + call("b", "Notify", "64", "1") + `; n != 1 {
		fmt.Println("an agent's notify woke", n)
	}
	<-notified
	fmt.Println("host woken", withdraw())
	_, withdraw = B.WaitNotify(a, 64)
	fmt.Println("host withdrawn", withdraw())
	fmt.Println("host withdrawn again", withdraw())

	go func() { done <- ` + call("a", "Wait32", "128", "0", "-1") + ` }()
	for B.Notify(b, 128, -1) == 0 {
		runtime.Gosched()
	}
	fmt.Println("host notify", <-done)

	var lost atomic.Int64
	var wg sync.WaitGroup
	for lane, m := range []*B.Module{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			addr := int64(256 + lane)
			for i := range int32(200000) {
				` + call("m", "Store8", "addr", "i") + `
				if byte(` + call("m", "Load32", "256") + `>>(8*lane)) != byte(i) {
					lost.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	fmt.Println("lost", lost.Load())

	` + call("b", "ReleaseMemory") + `
	fmt.Println("pages after the joined release", ` + call("a", "GrowMemory", "0") + `)

	ended := make(chan any)
	go func() {
		defer func() { ended <- recover() }()
		` + call("a", "Wait32", "512", "0", "-1") + `
	}()
	B.EndAgents(a, "stopped")
	fmt.Println("ended", <-ended)
`)
				src := "package main\n\nimport (\n\t\"fmt\"\n\t\"runtime\"\n\t\"sync\"\n\t\"sync/atomic\"\n\n" + imports + ")\n\nfunc main() {\n" + body + "}\n"
				opts := transpile.Options{PureOnly: backend == "pure", Memory64InstanceLimit: true}
				t.Parallel()
				dir := buildMem64Main(t, "cg_host_agents.wasm", src, codegen.WithMultiPackageThreshold(opts, threshold))
				if got := runMem64(t, dir); got != want {
					t.Fatalf("results =\n%s\nwant\n%s\nprogram:\n%s", got, want, fmt.Sprint(src))
				}
			})
		}
	}
}
