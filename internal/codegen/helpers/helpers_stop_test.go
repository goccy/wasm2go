package helpers

import (
	"errors"
	"testing"
)

// waitEnd runs wait and returns what it panics with, or nil if it returns.
func waitEnd(wait func()) (end any) {
	defer func() { end = recover() }()
	wait()
	return nil
}

// Once the instance has ended (stopAgents), a parked wait — forever or with a
// timeout — and a wait that begins later panic with the end instead of
// returning, and the first end is the one.
func TestStopAgentsEndsTheWaits(t *testing.T) {
	m := newMemModuleM(64)
	m.memShared = true
	m.threads.nextTID.Store(1) // a sibling agent exists to notify
	parked := make(chan uint64)
	m.threads.parkedHook = parked
	atomicStore32(m, 0, 0, 0)
	ended := make(chan any, 2)
	go func() { ended <- waitEnd(func() { atomicWait32(m, 0, 0, 0, -1) }) }()
	go func() { ended <- waitEnd(func() { atomicWait32(m, 0, 0, 0, 1<<62) }) }()
	<-parked
	<-parked
	m.threads.parkedHook = nil
	end := &struct{ code int }{7}
	stopAgents(m, end)
	stopAgents(m, &struct{ code int }{8})
	for range 2 {
		if got := <-ended; got != end {
			t.Fatalf("a parked wait ended with %v, want %v", got, end)
		}
	}
	if got := waitEnd(func() { atomicWait32(m, 0, 0, 0, -1) }); got != end {
		t.Fatalf("a wait after the end ended with %v, want %v", got, end)
	}
}

// A wait that faults as it reads its address, in memory that the host has
// unmapped, lets go of the lock: the end of its thread takes it again.
func TestAWaitThatFaultsKeepsNoLock(t *testing.T) {
	m := newMemModuleM(64)
	m.memShared = true
	m.M = nil
	if waitEnd(func() { atomicWait32(m, 0, 0, 0, -1) }) == nil {
		t.Fatal("the wait read memory that is not there")
	}
	if !m.threads.parkMu.TryLock() {
		t.Fatal("the wait keeps the lock")
	}
	m.threads.parkMu.Unlock()
}

// The agent's goroutine tells the ended of onAgentEnd of the agent's module
// once its start has returned, and once one that unwinds with the end of the
// instance has unwound: the WASI host forgets the thread then.
func TestOnAgentEndTellsOfEachAgent(t *testing.T) {
	m := newMemModuleM(64)
	var agents []*Module
	m.threadStart = func(child *Module, tid, arg int32) {
		agents = append(agents, child)
		if arg == 1 {
			panic(&instanceEnd{})
		}
	}
	ended := make(chan *Module, 2)
	onAgentEnd(m, func(agent *Module) { ended <- agent })
	for arg := range int32(2) {
		threadSpawn(m, arg)
		if got := <-ended; got != agents[arg] {
			t.Fatalf("agent %d: ended was told of %p, want the agent's module %p", arg, got, agents[arg])
		}
	}
	ThreadsWait(m)
}

// A thread ends quietly with an end of the instance that says so, and with what
// its waits panic with, whatever value the host gave EndAgents. Anything else is
// a trap.
func TestEndsThread(t *testing.T) {
	type slice []string
	end, uncomparable := errors.New("end"), any(slice{"end"})
	for _, c := range []struct {
		name   string
		end, r any
		want   bool
	}{
		{"an end that says so", nil, &instanceEnd{}, true},
		{"the value of the host", "end", "end", true},
		{"a value that is not comparable", uncomparable, uncomparable, true},
		{"another one of its type", uncomparable, slice{"trap"}, false},
		{"the error of the host", end, end, true},
		{"a trap before the end", nil, "trap", false},
		{"a trap after the end", "end", "trap", false},
		{"an error after the end", end, errors.New("trap"), false},
	} {
		m := newMemModuleM(64)
		if c.end != nil {
			EndAgents(m, c.end)
		}
		if got := endsThread(m, c.r); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// instanceEnd is a panic value that ends the instance, as the WASI host's
// ends do.
type instanceEnd struct{}

func (*instanceEnd) endsInstance() {}
