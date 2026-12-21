package finalmask

import (
	"context"
	"errors"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/mux"
)

func TestMKCPPathRecovery(t *testing.T) {
	const cycles = 2
	f := newLoopback(t, false, cycles*fixtureTimeout)
	f.clientMask = ClientWithRecovery(f.client)
	verifyMKCPRecovery(t, f, false, cycles)
	if err := f.client.Close(); err != nil {
		t.Fatal(err)
	}
	if st := f.client.Stats(); st.Active != 0 || st.Connecting != 0 || st.Restarts != cycles {
		t.Fatalf("unexpected worker activity after close: %+v", st)
	}
	// TURN deallocation is asynchronous. Check before fixture shutdown.
	for f.turn.Allocations() != 0 {
		select {
		case <-f.ctx.Done():
			t.Fatalf("TURN allocations after close: %d", f.turn.Allocations())
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// Both application readers remain parked while only probes flow.
func TestPathIdle(t *testing.T) {
	f := loopback(t)
	server, err := f.serverMask.ListenUDP(f.ctx, f.dest.RawNetAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := ClientWithRecovery(f.client).DialUDP(f.ctx, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	end := time.Now().Add(pathSilence + 3*pathInterval)
	if err := server.SetReadDeadline(end); err != nil {
		t.Fatal(err)
	}
	if err := client.SetReadDeadline(end); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := server.ReadFrom(make([]byte, MaxPacket))
		done <- err
	}()
	if _, err := client.Read(make([]byte, MaxPacket)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("idle client read: %v", err)
	}
	if err := <-done; !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("idle server read: %v", err)
	}
	if st := f.client.Stats(); st.Active != 1 || st.Restarts != 0 || f.turn.Allocations() != 1 {
		t.Fatalf("unexpected churn on idle path: %+v", st)
	}
}

type pathStub struct {
	net.PacketConn
	workers, active, restarts atomic.Int32
	handovers, attempts       atomic.Int32
	writes                    chan pathFrame
	closed                    chan struct{}
	incoming                  [][]byte
	onStats                   chan func()
}

func (s *pathStub) Stats() turnrelay.Stats {
	select {
	case hook := <-s.onStats:
		hook()
	default:
	}
	return turnrelay.Stats{Workers: int(s.workers.Load()), Active: int(s.active.Load()), Restarts: int(s.restarts.Load())}
}
func (s *pathStub) Handover(string) { s.handovers.Add(1) }
func (s *pathStub) Close() error {
	close(s.closed)
	return nil
}
func (s *pathStub) WriteTo(p []byte, _ net.Addr) (int, error) {
	s.attempts.Add(1)
	select {
	case s.writes <- pathFrame(p):
		return len(p), nil
	case <-s.closed:
		return 0, net.ErrClosed
	}
}
func (s *pathStub) ReadFrom(p []byte) (int, net.Addr, error) {
	if len(s.incoming) == 0 {
		return 0, nil, net.ErrClosed
	}
	b := s.incoming[0]
	s.incoming = s.incoming[1:]
	return copy(p, b), nil, nil
}

func newPathStub(t *testing.T, ctx context.Context, capacity int) (*pathStub, *pathConn) {
	t.Helper()
	s := &pathStub{
		writes:  make(chan pathFrame, capacity),
		closed:  make(chan struct{}),
		onStats: make(chan func(), 1),
	}
	s.workers.Store(1)
	s.active.Store(1)
	c := watchPath(ctx, s, nil, s)
	t.Cleanup(func() { c.Close() })
	synctest.Wait()
	return s, c
}

func (s *pathStub) checkAfter(t *testing.T, d time.Duration, want int) {
	t.Helper()
	time.Sleep(d)
	synctest.Wait()
	if got := int(s.handovers.Load()); got != want {
		t.Fatalf("got %d handovers, want %d", got, want)
	}
}

func (s *pathStub) latestReply(t *testing.T) pathFrame {
	t.Helper()
	var p pathFrame
	for len(s.writes) > 0 {
		p = <-s.writes
	}
	if p[0] != pathRequest || p[1] != pathVersion {
		t.Fatal("expected a fresh probe")
	}
	p[0] = pathResponse
	return p
}

func TestPathIgnoresUnrelatedTraffic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, c := newPathStub(t, t.Context(), 64)
		f := framed{PacketConn: c, control: c.acceptReply}
		s.checkAfter(t, pathInterval, 0)
		first := <-s.writes
		first[0] = pathResponse
		s.checkAfter(t, pathFresh+pathInterval, 0)
		current := <-s.writes
		for len(s.writes) > 0 {
			current = <-s.writes
		}
		wrong := current
		wrong[0] = pathResponse
		wrong[2] ^= 1
		version := current
		version[0] = pathResponse
		version[1]++
		s.incoming = [][]byte{mux.EncodeProbe(1), first[:], current[:], wrong[:], version[:], {0, 42}}
		var p [1]byte
		if n, _, err := f.ReadFrom(p[:]); err != nil || n != 1 || p[0] != 42 {
			t.Fatalf("framing: %d %v %v", n, p, err)
		}
		s.checkAfter(t, pathSilence-pathFresh-pathInterval, 1)
		s.checkAfter(t, pathCooldown-pathInterval, 1)
		s.checkAfter(t, pathInterval, 2)
	})
}

func TestPathDelayedRepliesAndLoss(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, c := newPathStub(t, t.Context(), 64)
		// Each reply crosses multiple later requests. Drop all other probes.
		var reply pathFrame
		for range 5 {
			s.checkAfter(t, 3*pathInterval, 0)
			reply = s.latestReply(t)
			s.checkAfter(t, 3*pathInterval, 0)
			c.acceptReply(reply[:], nil)
			synctest.Wait()
		}
		// A replay cannot extend the observation window.
		s.checkAfter(t, pathInterval, 0)
		c.acceptReply(reply[:], nil)
		s.checkAfter(t, pathSilence-pathInterval, 1)
	})
}

func TestPathBlockedWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		s, c := newPathStub(t, ctx, 0)
		s.checkAfter(t, pathInterval+pathSilence, 1)
		if n := s.attempts.Load(); n != 1 {
			t.Fatalf("got %d writes, want one blocked probe", n)
		}
		cancel()
		synctest.Wait()
		select {
		case <-c.done:
		default:
			t.Fatal("cancellation left the blocked writer running")
		}
		s.checkAfter(t, 2*pathCooldown, 1)
	})
}

func TestPathCoreReconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, c := newPathStub(t, t.Context(), 0)
		s.active.Store(0)
		s.checkAfter(t, 2*pathSilence, 0)
		s.active.Store(1)
		s.checkAfter(t, pathSilence, 0)
		s.restarts.Add(1)
		s.checkAfter(t, pathSilence, 0)
		c.Close()
		s.checkAfter(t, pathCooldown, 0)
	})
}

func TestPathOtherWorkerRestarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := newPathStub(t, t.Context(), 64)
		s.workers.Store(2)
		// One silent active worker, while the other repeatedly fails setup.
		s.checkAfter(t, pathInterval, 0)
		for range 3 {
			s.restarts.Add(1)
			s.checkAfter(t, pathSilence/4, 0)
		}
		s.restarts.Add(1)
		s.checkAfter(t, pathSilence/4, 1)
	})
}

func TestPathDialerClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, c := newPathStub(t, t.Context(), 0)
		s.checkAfter(t, pathInterval, 0)
		s.active.Store(0)
		if _, _, err := c.ReadFrom(nil); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("read: %v", err)
		}
		synctest.Wait()
		select {
		case <-c.done:
		default:
			t.Fatal("closed dialer left the monitor running")
		}
	})
}

func TestPathReplyDuringStats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, c := newPathStub(t, t.Context(), 64)
		// Silence starts on the first tick. On the tick that would trigger
		// handover, a valid reply arrives while the monitor is sampling Core.
		s.checkAfter(t, pathSilence, 0)
		reply := s.latestReply(t)
		s.onStats <- func() {
			wrong := reply
			wrong[2] ^= 1
			c.acceptReply(wrong[:], nil)
			c.acceptReply(reply[:], nil)
		}
		s.checkAfter(t, pathInterval, 0)
		s.checkAfter(t, pathSilence-pathInterval, 0)
		s.checkAfter(t, pathInterval, 1)
	})
}

func TestPathRepeatedOutages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, c := newPathStub(t, t.Context(), 64)
		s.checkAfter(t, pathInterval, 0)
		for i := range 2 {
			s.checkAfter(t, pathSilence-pathInterval, i)
			s.checkAfter(t, pathInterval, i+1)
			s.restarts.Add(1)
			s.checkAfter(t, pathInterval, i+1)
			// A reply on the replacement path ends cooldown. The next
			// outage can then trigger well before the old retry time.
			reply := s.latestReply(t)
			c.acceptReply(reply[:], nil)
			synctest.Wait()
		}

		// The third replacement is also silent. A delayed pre-handover
		// response is still young but must not end cooldown.
		s.checkAfter(t, pathSilence-pathInterval, 2)
		stale := s.latestReply(t)
		s.checkAfter(t, pathInterval, 3)
		s.restarts.Add(1)
		s.checkAfter(t, pathInterval, 3)
		c.acceptReply(stale[:], nil)
		s.checkAfter(t, pathCooldown-2*pathInterval, 3)
		s.checkAfter(t, pathInterval, 4)
	})
}
