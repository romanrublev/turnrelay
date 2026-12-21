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
	f := loopback(t)
	f.clientMask = ClientWithRecovery(f.client)
	verifyMKCPRecovery(t, f, false, 1)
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
}

func (s *pathStub) Stats() turnrelay.Stats {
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
	s := &pathStub{writes: make(chan pathFrame, capacity), closed: make(chan struct{})}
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
			for len(s.writes) > 0 {
				reply = <-s.writes
			}
			if reply[0] != pathRequest || reply[1] != pathVersion {
				t.Fatal("invalid probe")
			}
			s.checkAfter(t, 3*pathInterval, 0)
			reply[0] = pathResponse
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
