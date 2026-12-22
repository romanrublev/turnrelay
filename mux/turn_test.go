package mux

import (
	"context"
	"errors"
	"net"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/romanrublev/turnrelay/provider"
	"github.com/romanrublev/turnrelay/relay"
)

func TestTURNPlanRetryCycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		creds := staticCreds{provider.Credential{Relays: []string{"127.0.0.1:3478"}}}
		routes := []TURNRoute{{Creds: creds, Transport: relay.TransportUDP}, {Creds: creds, Transport: relay.TransportTCP}}
		plan, err := NewTURNPlan(routes, 0, false)
		if err != nil {
			t.Fatal(err)
		}
		routes[1].Transport = relay.TransportUDP
		var attempts []string
		var times []time.Time
		p := New(Options{Workers: 1, Peer: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}, TURNPlan: plan,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) != 5*time.Second {
					t.Error("wrong attempt deadline")
				}
				attempts = append(attempts, network)
				times = append(times, time.Now())
				return nil, errors.New("offline")
			}})
		p.Start(t.Context())
		time.Sleep(3100 * time.Millisecond)
		p.Close() // Join the writer before inspecting its schedule.
		if len(attempts) < 4 || !slices.Equal(attempts[:4], []string{"udp", "tcp", "udp", "tcp"}) {
			t.Fatalf("route order: %v", attempts)
		}
		// Jitter on a 2s initial backoff gives a delay in [1s, 3s).
		if gap := times[2].Sub(times[1]); gap < time.Second || gap >= 3*time.Second || times[0] != times[1] || times[2] != times[3] {
			t.Fatalf("expected backoff only between cycles, got %v", times)
		}
	})
}
