package codegen_test

import (
	"bytes"
	"runtime"
	"strconv"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
)

// TestSharedImageErrors pins the texts of the shared images' errors, and that
// they wrap the error that they are about.
func TestSharedImageErrors(t *testing.T) {
	if runtime.GOOS == "windows" || strconv.IntSize == 32 {
		t.Skip("no mmap, so no image is made, or none of more than 4 GiB")
	}
	mod := readFixture(t, "cg_frame.wasm") // has no data segment
	var buf bytes.Buffer
	res, err := codegen.Translate(&buf, mod, codegen.Options{Package: "pkg", OutputImportPath: "gentest/pkg"})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}

	const main = `package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	"gentest/pkg"
)

func main() {
	const ceil = 64 << 20
	refused := errors.New("refused")
	wraps := func(err, wrapped error) { fmt.Println(err, errors.Is(err, wrapped)) }
	// image makes an image of a memory with a byte at each of n places.
	image := func(size, first, n int) *pkg.SharedImage {
		return pkg.NewSharedMemoryImage(size, func(w io.WriterAt) error {
			for i := range n {
				if _, err := w.WriteAt([]byte{1}, int64(first+i<<19)); err != nil {
					return err
				}
			}
			return nil
		})
	}

	fmt.Println(image(0, 0, 0).Err())
	fmt.Println(image(ceil, ceil, 1).Err())
	wraps(image(ceil, 0, 100).Err(), errors.ErrUnsupported)
	wraps(pkg.NewSharedMemoryImage(ceil, func(io.WriterAt) error { return refused }).Err(), refused)
	wraps(pkg.NewSharedSnapshot(func() (*pkg.Module, error) { return nil, refused }).Err(), refused)
	wraps(pkg.NewSharedSnapshotInPlace(ceil, func([]byte) (*pkg.Module, error) { return nil, refused }).Err(), refused)
	fmt.Println(pkg.NewSharedSnapshot(func() (*pkg.Module, error) { return pkg.New(), nil }).Err())
	fmt.Println(pkg.NewSharedSnapshotInPlace(ceil, func(mem []byte) (*pkg.Module, error) {
		return pkg.NewWithMemory(mem, pkg.InitialMemoryBytes), nil
	}).Err())

	_, err := image(ceil, 0, 1).Memory(1)
	fmt.Println(err)
	_, err = image(5<<30, 0, 1).Memory(5 << 30)
	fmt.Println(err)
	_, err = pkg.MapMemory(0)
	fmt.Println(err)

	// The text of an error can be in the memory, which a failure unmaps.
	fmt.Println(pkg.NewSharedSnapshotInPlace(ceil, func(mem []byte) (*pkg.Module, error) {
		return nil, textIn(mem[:copy(mem, "in memory")])
	}).Err())
	fmt.Println(pkg.NewSharedSnapshot(func() (*pkg.Module, error) { return nil, (*fs.PathError)(nil) }).Err())

	if err := os.Setenv("TMPDIR", "/no such directory"); err != nil {
		panic(err)
	}
	err = image(ceil, 0, 1).Err()
	var path *fs.PathError
	fmt.Println(errors.As(err, &path) && err.Error() == "wasm2go: shared memory image: "+path.Error(), errors.Is(err, fs.ErrNotExist))
	// The caller's error is the first one of its type.
	err = pkg.NewSharedSnapshot(func() (*pkg.Module, error) { return nil, os.NewSyscallError("connect", refused) }).Err()
	var call *os.SyscallError
	fmt.Println(errors.As(err, &call) && call.Syscall == "connect")
}

type textIn []byte

func (b textIn) Error() string { return string(b) }
`
	got := runGoSnippetNoRace(t, buf.String(), main, res.Sidecars, filesWithAux(res))
	const want = `wasm2go: a memory image of 0 bytes
wasm2go: writing the shared memory image: wasm2go: 1 bytes at 67108864 are outside the memory image (67108864 bytes)
wasm2go: a memory image written in 100 places apart, more than 16: unsupported operation true
wasm2go: writing the shared memory image: refused true
wasm2go: building the shared memory image: refused true
wasm2go: building the shared memory image: refused true
wasm2go: shared memory image: no data segments were installed (dataEnd=0, size=65536)
wasm2go: shared memory image: no data segments were installed (dataEnd=0, size=65536)
wasm2go: memory ceiling 1 is below the image (67108864 bytes)
wasm2go: the memory image (5368709120 bytes) is longer than the memory may be (4294967296 bytes)
wasm2go: a memory ceiling of 0 bytes holds no memory
wasm2go: building the shared memory image: in memory
wasm2go: building the shared memory image: <nil>
true true
true
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}
