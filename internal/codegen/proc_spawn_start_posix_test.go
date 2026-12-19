//go:build darwin || linux

package codegen

import (
	"bytes"
	"encoding/binary"
	"os"
	"slices"
	"syscall"
	"testing"
)

// StartProcess starts the command in place of syscall.StartProcess: it gets
// what the command runs and the descriptors of its streams, and the runtime
// waits for the pid it returns. Its error is the spawn's errno.
func TestWasi_ProcSpawnStartProcess(t *testing.T) {
	if _, err := os.Stat("/bin/echo"); err != nil {
		t.Skip("/bin/echo not available")
	}
	w, m := newTestStubs(t, "/")
	var out bytes.Buffer
	w.cfg.Stdout, w.cfg.Stderr, w.cfg.Stdin = &out, &bytes.Buffer{}, bytes.NewReader(nil)
	type call struct {
		path string
		argv []string
	}
	var calls []call
	var startErr error
	w.cfg.StartProcess = func(path string, argv []string, attr *syscall.ProcAttr) (int, error) {
		calls = append(calls, call{path, argv})
		if startErr != nil {
			return 0, startErr
		}
		pid, _, err := syscall.StartProcess(path, argv, attr)
		return pid, err
	}
	pathOff := writeCStr(m, 1000, "/bin/echo")
	argvOff := writeArgv(m, 2000, 3000, []string{"/bin/echo", "started"})
	const pidOff, statusOff int32 = 4000, 4004

	if rc := w.Proc_spawn(m, pathOff, argvOff, 0, -1, -1, -1, 0, pidOff); rc != _wasiESUCCESS {
		t.Fatalf("Proc_spawn rc=%d", rc)
	}
	if rc := w.Proc_wait(m, int32(binary.LittleEndian.Uint32(m.memory[pidOff:])), 0, statusOff); rc != _wasiESUCCESS {
		t.Fatalf("Proc_wait rc=%d", rc)
	}
	if status := binary.LittleEndian.Uint32(m.memory[statusOff:]); status != 0 {
		t.Errorf("status = %#x, want 0", status)
	}
	if got := out.String(); got != "started\n" {
		t.Errorf("output %q, want %q", got, "started\n")
	}
	if len(calls) != 1 || calls[0].path != "/bin/echo" || !slices.Equal(calls[0].argv, []string{"/bin/echo", "started"}) {
		t.Errorf("StartProcess was called with %+v, want /bin/echo [/bin/echo started] once", calls)
	}

	startErr = syscall.EPERM
	if rc := w.Proc_spawn(m, pathOff, argvOff, 0, -1, -1, -1, 0, pidOff); rc != -_wasiEPERM {
		t.Errorf("Proc_spawn when StartProcess fails with EPERM rc=%d, want -EPERM", rc)
	}
}
