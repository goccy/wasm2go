package codegen_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// TestSharedMemoryImage pins NewSharedMemoryImage: an image of a memory the
// caller writes holds what was written and zeros elsewhere, which are
// anonymous memory, not the image's file (on Linux, where /proc/self/maps
// tells); each instance on it writes pages of its own; and a write outside
// the memory, or the writer's own error, is the image's error. A fork of an
// instance on it holds the image, what the instance wrote, and anonymous
// zeros elsewhere. An image longer than the memory may be, or written in too
// many places apart, gives no memory.
func TestSharedMemoryImage(t *testing.T) {
	bin := testfixture.Wasm(t, "sharedmem_ceiling.wasm")
	mod, err := wasm.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	res, err := codegen.Translate(&buf, mod, codegen.Options{Package: "pkg", OutputImportPath: "gentest/pkg"})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}

	main := `package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"unsafe"

	"gentest/pkg"
)

// anonymous reports whether the address of b[0] lies in memory that maps no
// file; true where /proc/self/maps does not tell.
func anonymous(b []byte) bool {
	if runtime.GOOS != "linux" {
		return true
	}
	f, err := os.Open("/proc/self/maps")
	if err != nil {
		panic(err)
	}
	defer f.Close()
	addr := uint64(uintptr(unsafe.Pointer(&b[0])))
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		// start-end perms offset dev inode [path]
		fields := strings.Fields(lines.Text())
		bounds := strings.SplitN(fields[0], "-", 2)
		start, _ := strconv.ParseUint(bounds[0], 16, 64)
		end, _ := strconv.ParseUint(bounds[1], 16, 64)
		if start <= addr && addr < end {
			return fields[4] == "0"
		}
	}
	panic("the address is in no mapping")
}

func main() {
	const ceil = 64 << 20

	// The memory of an instance, saved as a caller would keep it.
	src, err := pkg.MapMemory(ceil)
	if err != nil {
		fmt.Println("map:", err)
		return
	}
	m := pkg.NewWithMemory(src, pkg.InitialMemoryBytes)
	m.Touch(123)
	saved := append([]byte(nil), src[:pkg.InitialMemoryBytes]...)

	img := pkg.NewSharedMemoryImage(ceil, func(w io.WriterAt) error {
		if _, err := w.WriteAt(saved, 0); err != nil {
			return err
		}
		_, err := w.WriteAt([]byte{7}, 32<<20)
		return err
	})
	if img.Err() != nil {
		fmt.Println("image:", img.Err())
		return
	}
	mem, err := img.Memory(ceil)
	if err != nil {
		fmt.Println("image map:", err)
		return
	}
	hole := mem[16<<20:]
	fmt.Print(mem[32<<20], " ", hole[0], " ", anonymous(hole), " ", anonymous(mem[32<<20:]) == (runtime.GOOS != "linux"), " ")
	mem[32<<20] = 8
	instance := func() *pkg.Module {
		mem, err := img.Memory(ceil)
		if err != nil {
			panic(err)
		}
		return pkg.NewFromSnapshot(mem, pkg.InitialMemoryBytes, nil)
	}
	a := instance()
	fmt.Print(a.Peek())
	a.Touch(5)
	other, err := img.Memory(ceil)
	if err != nil {
		panic(err)
	}
	fmt.Print(" ", a.Peek(), " ", instance().Peek(), " ", other[32<<20])

	forked, err := img.Memory(ceil)
	if err != nil {
		panic(err)
	}
	// The parent's memory is the image's whole length: a fork holds the
	// memory, not what lies past it.
	parent := pkg.NewFromSnapshot(forked, ceil, nil)
	forked[48<<20] = 9
	child, _, _, err := pkg.ForkMemory(parent)
	if err != nil {
		panic(err)
	}
	fmt.Printf(" %d%d%d %t", child[32<<20], child[48<<20], child[16<<20], anonymous(child[16<<20:]))

	// An instance whose memory is shorter than the image, which has a range
	// half a memory past its end (too far for fillImageGaps to join): that
	// range is no part of what a fork keeps. The instance writes its whole
	// memory, so that the fork (where the host tells which pages it wrote)
	// makes a new image of it.
	const size = pkg.InitialMemoryBytes
	edge := pkg.NewSharedMemoryImage(ceil, func(w io.WriterAt) error {
		if _, err := w.WriteAt(saved, 0); err != nil {
			return err
		}
		_, err := w.WriteAt([]byte{7}, size+size/2)
		return err
	})
	short, err := edge.Memory(ceil)
	if err != nil {
		panic(err)
	}
	small := pkg.NewFromSnapshot(short, size, nil)
	for i := range short[:size] {
		short[i] = 1
	}
	smallChild, _, _, err := pkg.ForkMemory(small)
	if err != nil {
		panic(err)
	}
	fmt.Print(" ", smallChild[size-1])

	long := pkg.NewSharedMemoryImage(5<<30, func(w io.WriterAt) error {
		_, err := w.WriteAt([]byte{1}, 9<<29)
		return err
	})
	_, err = long.Memory(5 << 30)
	fmt.Print(" ", long.Err() == nil && err != nil)
	scattered := pkg.NewSharedMemoryImage(ceil, func(w io.WriterAt) error {
		for i := range 100 {
			if _, err := w.WriteAt([]byte{1}, int64(i)<<19); err != nil {
				return err
			}
		}
		return nil
	})
	fmt.Print(" ", errors.Is(scattered.Err(), errors.ErrUnsupported))

	outside := pkg.NewSharedMemoryImage(ceil, func(w io.WriterAt) error {
		_, err := w.WriteAt([]byte{1}, ceil)
		return err
	})
	fmt.Print(" ", outside.Err() != nil)
	refused := errors.New("refused")
	failed := pkg.NewSharedMemoryImage(ceil, func(w io.WriterAt) error { return refused })
	fmt.Println("", errors.Is(failed.Err(), refused))
}
`
	got := runGoSnippetNoRace(t, buf.String(), main, res.Sidecars, filesWithAux(res))
	const want = "7 0 true true 123 5 123 7 790 true 1 true true true true"
	if strings.TrimSpace(got) != want {
		t.Errorf("memory image semantics: got %q, want %q", got, want)
	}
}
