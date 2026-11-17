package exit

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"
)

func TestServerJoinsResolversAndClosesSockets(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, 2)
	stopped := make(chan struct{}, 2)
	resolver := func(ctx context.Context, host string) ([]netip.Addr, error) {
		started <- struct{}{}
		<-ctx.Done()
		stopped <- struct{}{}
		return nil, ctx.Err()
	}
	s := NewServer(pc, ServerOptions{Resolver: resolver})
	defer s.Close()
	done := make(chan error, 1)
	go func() { done <- s.Serve(t.Context()) }()
	c := newClient(t, pc.LocalAddr())
	dest := M.ParseSocksaddrHostPort("blocked.test", 53)
	udp, err := c.ListenPacket(t.Context(), dest)
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	if _, err := udp.WriteTo([]byte("x"), dest); err != nil {
		t.Fatal(err)
	}
	st, err := c.DialContext(t.Context(), "tcp", dest)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for range 2 {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("missing TCP or UDP lookup")
		}
	}
	s.amu.Lock()
	a := s.assocs[assocKey(c.pipe.LocalAddr(), udp.(*clientAssoc).id)]
	s.amu.Unlock()
	if a == nil {
		t.Fatal("missing association")
	}
	go s.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Serve stuck during Close")
	}
	if len(stopped) != 2 {
		t.Fatal("Serve returned before TCP and UDP resolvers stopped")
	}
	if _, _, err := a.pc.ReadFrom(make([]byte, 1)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("unclosed outbound socket: %v", err)
	}
	s.amu.Lock()
	defer s.amu.Unlock()
	if len(s.assocs) != 0 {
		t.Fatal("server retained associations")
	}
}

type sessionPipe struct {
	net.PacketConn
	sessions sync.Map
}

func (p *sessionPipe) HasSession(a net.Addr) bool {
	_, ok := p.sessions.Load(a.String())
	return ok
}

func TestServerExpiresOnlyDepartedPeer(t *testing.T) {
	raw, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pipe := &sessionPipe{PacketConn: raw}
	s := NewServer(pipe, ServerOptions{AllowPrivate: true})
	defer s.Close()
	go s.Serve(t.Context())
	echo := udpEcho(t)
	send := func(a net.PacketConn) {
		t.Helper()
		if _, err := a.WriteTo([]byte("x"), echo); err != nil {
			t.Fatal(err)
		}
		a.SetReadDeadline(time.Now().Add(time.Second))
		if _, _, err := a.ReadFrom(make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
	}
	open := func() (*clientAssoc, *assoc) {
		t.Helper()
		c := newClient(t, raw.LocalAddr())
		pipe.sessions.Store(c.pipe.LocalAddr().String(), true)
		c.next = 0 // both peers use the same association number
		pc, err := c.ListenPacket(t.Context(), M.Socksaddr{})
		if err != nil {
			t.Fatal(err)
		}
		send(pc)
		s.amu.Lock()
		defer s.amu.Unlock()
		a := s.assocs[assocKey(c.pipe.LocalAddr(), 1)]
		if a == nil {
			t.Fatal("no server socket")
		}
		return pc.(*clientAssoc), a
	}
	_, first := open()
	second, other := open()
	pipe.sessions.Delete(first.peer.String())
	select {
	case <-first.done:
	case <-time.After(2 * time.Second):
		t.Fatal("expired session retained its UDP socket")
	}
	select {
	case <-other.done:
		t.Fatal("live peer stopped")
	default:
	}
	send(second)
}

func TestClientPipeFailureStopsAssociations(t *testing.T) {
	left, right := newLossyPair(0, 7)
	c := NewClient(left, right.self, ClientOptions{})
	defer c.Close()
	a, err := c.ListenPacket(t.Context(), M.Socksaddr{})
	if err != nil {
		t.Fatal(err)
	}
	left.Close()
	<-c.demux.done
	a.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, _, err := a.ReadFrom(make([]byte, 1)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("read: %v", err)
	}
	if _, err := c.ListenPacket(t.Context(), M.Socksaddr{}); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("new association: %v", err)
	}
}

func TestClientCanceledDialAndClosedQueue(t *testing.T) {
	left, right := newLossyPair(0, 7)
	c := NewClient(left, right.self, ClientOptions{})
	defer c.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.DialContext(ctx, "tcp", M.Socksaddr{}); !errors.Is(err, context.Canceled) || c.ks != nil {
		t.Fatalf("canceled dial: ks=%v err=%v", c.ks, err)
	}
	a, err := c.ListenPacket(t.Context(), M.Socksaddr{})
	if err != nil {
		t.Fatal(err)
	}
	a.(*clientAssoc).in <- udpItem{payload: []byte("late")}
	a.Close()
	if _, _, err := a.ReadFrom(make([]byte, 4)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("read from a closed association: %v", err)
	}
}

func TestInstanceCancellationReleasesListener(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	i, err := Listen(ctx, ListenConfig{Password: "test", Address: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	defer i.Close()
	cancel()
	joined := make(chan struct{})
	go func() { i.wg.Wait(); close(joined) }()
	select {
	case <-joined:
	case <-time.After(2 * time.Second):
		t.Fatal("idle instance failed to stop")
	}
	pc, err := net.ListenPacket("udp", i.Addr().String())
	if err != nil {
		t.Fatalf("canceled listener retained address: %v", err)
	}
	pc.Close()
}
