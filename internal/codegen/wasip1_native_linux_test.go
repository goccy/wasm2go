package codegen

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

// dupTo makes descriptor to a duplicate of from, closing what it was
// (dup2). (Package syscall has Dup2 on some Linux architectures only.)
func dupTo(from, to int) error { return syscall.Dup3(from, to, 0) }

// hostTellsPipeRoom reports whether the host tells how to write to a pipe
// without waiting whatever its mode (hostPipeWriteNow): a kernel that takes
// RWF_NOWAIT for a pipe, on an architecture whose pwritev2 is known.
func hostTellsPipeRoom() bool {
	_, known := hostSysPwritev2()
	return known && !hostPipeNowaitRefused.Load()
}

// statusUmask reads the umask of a status file, and fails for one it cannot
// read: ErrUnsupported for a status without a umask.
func TestStatusUmask(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if got, err := statusUmask(write("ok", "Name:\tx\nUmask:\t0027\nState:\tR\n")); err != nil || got != 0o027 {
		t.Fatalf("statusUmask = %o, %v; want 027", got, err)
	}
	if _, err := statusUmask(filepath.Join(dir, "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("statusUmask of a missing file: %v, want ErrNotExist", err)
	}
	if _, err := statusUmask(write("none", "Name:\tx\n")); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("statusUmask without a umask: %v, want ErrUnsupported", err)
	}
	if _, err := statusUmask(write("bad", "Umask:\t09\n")); err == nil || errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("statusUmask of a malformed umask: %v, want a parse error", err)
	}
}

// A connect of a Unix-domain socket that waits for room in the listener's
// backlog, with a send timeout, goes on waiting after a signal of the host
// process.
func TestHostConnect_UnixAfterASignal(t *testing.T) {
	if runtime.GOARCH == "386" || runtime.GOARCH == "s390x" {
		t.Skip("package syscall connects through socketcall(2) here")
	}
	socket := func(flags int) int {
		t.Helper()
		fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC|flags, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := syscall.Close(fd); err != nil {
				t.Error(err)
			}
		})
		return fd
	}
	addr, path := wasiSockAddr{family: wasiSockFamilyUnix}, filepath.Join(t.TempDir(), "s")
	listener, connecting := socket(0), socket(0)
	if err := errors.Join(
		hostBind(listener, addr, path),
		hostListen(listener, 0),
		hostConnect(socket(syscall.SOCK_NONBLOCK), addr, path), // takes the room there is
		setHostSocketTimeout(connecting, true, waitLimit),
	); err != nil {
		t.Fatal(err)
	}
	thread, done := make(chan int, 1), make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		thread <- syscall.Gettid()
		done <- hostConnect(connecting, addr, path)
	}()
	tid := <-thread
	// The number of the system call the thread is blocked in, if it is.
	for call := -1; call != hostSysConnect; {
		select {
		case err := <-done:
			t.Fatalf("connect has not waited: %v", err)
		default:
		}
		status, err := os.ReadFile(fmt.Sprintf("/proc/self/task/%d/syscall", tid))
		if err != nil {
			t.Skipf("the host does not tell what a thread is blocked in: %v", err)
		}
		if _, err := fmt.Sscan(string(status), &call); err != nil {
			call = -1 // running
		}
	}
	if err := syscall.Tgkill(os.Getpid(), tid, syscall.SIGURG); err != nil {
		t.Fatal(err)
	}
	conn, _, err := syscall.Accept4(listener, syscall.SOCK_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(within(t, "connect", done), syscall.Close(conn)); err != nil {
		t.Fatal(err)
	}
}
