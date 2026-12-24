package relay_test

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/stun/v4"
	"github.com/romanrublev/turnrelay/relay"
	"github.com/romanrublev/turnrelay/relay/turntest"
)

type dropRelease struct {
	net.Conn
	sent atomic.Int32
}

func (s *dropRelease) Write(p []byte) (int, error) {
	var msg stun.Message
	if stun.IsMessage(p) && stun.Decode(p, &msg) == nil && msg.Type == stun.NewType(stun.MethodRefresh, stun.ClassRequest) {
		if life, err := msg.Get(stun.AttrLifetime); err == nil && len(life) == 4 && [4]byte(life) == [4]byte{} && s.sent.Add(1) == 1 {
			return len(p), nil
		}
	}
	return s.Conn.Write(p)
}

func TestReleaseRetriesLostRefresh(t *testing.T) {
	server := turntest.Start(t)
	var socket *dropRelease
	a, err := relay.Allocate(t.Context(), relay.Options{Transport: relay.TransportUDP, Server: server.Addr(), Username: server.Username, Password: server.Password,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := new(net.Dialer).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			socket = &dropRelease{Conn: c}
			return socket, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(time.Second); server.Allocations() != 0 && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	if socket.sent.Load() != 2 || server.Allocations() != 0 {
		t.Fatalf("sent %d, live %d", socket.sent.Load(), server.Allocations())
	}
}
