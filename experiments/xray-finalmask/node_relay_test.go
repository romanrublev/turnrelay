package finalmask

import (
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/turn/v5"
)

type relayNode struct {
	addr             string
	exit             net.IP
	link             relayLink
	server           *turn.Server
	client           atomic.Pointer[net.UDPAddr]
	created, deleted atomic.Int64
}

func (r *relayNode) start(t *testing.T) *relaySocket {
	t.Helper()
	pc, err := net.ListenPacket("udp4", r.addr)
	if err != nil {
		t.Fatal(err)
	}
	r.addr = pc.LocalAddr().String()
	ip := pc.LocalAddr().(*net.UDPAddr).IP
	const realm = "turnrelay.test"
	key := turn.GenerateAuthKey("user", realm, "pass")
	socket := relayWrap(pc, &r.link)
	r.server, err = turn.NewServer(turn.ServerConfig{
		Realm: realm,
		AuthHandler: func(a *turn.RequestAttributes) (string, []byte, bool) {
			return a.Username, key, a.Username == "user" && a.Realm == realm
		},
		PacketConnConfigs: []turn.PacketConnConfig{{
			PacketConn:            socket,
			RelayAddressGenerator: &turn.RelayAddressGeneratorStatic{Address: ip.String(), RelayAddress: ip},
			PermissionHandler:     func(_ net.Addr, peer net.IP) bool { return peer.Equal(r.exit) },
		}},
		EventHandler: turn.EventHandler{
			OnAllocationCreated: func(src, _ net.Addr, _, _, _ string, _ net.Addr, _ int) {
				client, _ := src.(*net.UDPAddr)
				r.client.Store(client)
				r.created.Add(1)
			},
			OnAllocationDeleted: func(_, _ net.Addr, _, _, _ string) { r.deleted.Add(1) },
		},
	})
	if err != nil {
		_ = socket.Close()
		t.Fatal(err)
	}
	return socket
}

func (r *relayNode) close(t *testing.T) {
	if r.server != nil {
		if err := r.server.Close(); err != nil {
			t.Fatal(err)
		}
		r.server = nil
	}
}

// The read loop and socket cleanup can outlive Server.Close. Count events
// across both instances so a late deletion cannot hide a leaked allocation.
func (r *relayNode) live() int64 { return r.created.Load() - r.deleted.Load() }

func relayIP(t *testing.T, name string) net.IP {
	t.Helper()
	addr, err := netip.ParseAddr(os.Getenv(name))
	if err != nil || !addr.Is4() || !addr.IsPrivate() {
		t.Fatalf("%s must be a private IPv4 address", name)
	}
	return addr.AsSlice()
}

func relayInt(t *testing.T, name string, minimum int) int {
	t.Helper()
	v, err := strconv.Atoi(os.Getenv(name))
	if err != nil || v < minimum {
		t.Fatalf("invalid %s", name)
	}
	return v
}

func relayWait(t *testing.T, flag string) {
	t.Helper()
	for end := time.Now().Add(90 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat("/lab/stop"); err == nil {
			t.Fatalf("stopped waiting for %s", flag)
		}
		if _, err := os.Stat("/lab/" + flag); err == nil {
			return
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	t.Fatalf("timeout waiting for %s", flag)
}

func relayWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	path = "/lab/" + path
	if err := os.WriteFile(path+".tmp", data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		t.Fatal(err)
	}
}

func TestNodeRelay(t *testing.T) {
	if os.Getenv("NODE_ROLE") != "relay" {
		t.Skip("only in isolated TURN node")
	}
	addr := relayIP(t, "NODE_TURN")
	exit := relayIP(t, "NODE_EXIT")

	delay := relayInt(t, "NODE_DELAY_MS", 0)
	drop := relayInt(t, "NODE_DROP_EVERY", 0)
	trials := relayInt(t, "NODE_TRIALS", 1)
	fault := os.Getenv("NODE_FAULT")
	if fault != "none" && fault != "pause" && fault != "restart" && fault != "keepalive" {
		t.Fatal("invalid NODE_FAULT")
	}
	for i := 1; i <= trials; i++ {
		r := &relayNode{
			addr: net.JoinHostPort(addr.String(), "3478"), exit: exit,
			link: relayLink{delay: time.Duration(delay) * time.Millisecond, dropEvery: drop},
		}
		r.trial(t, i, fault)
	}
	relayWrite(t, fmt.Sprintf("closed-%d", trials), nil)
}

func (r *relayNode) trial(t *testing.T, n int, fault string) {
	r.start(t)
	defer r.close(t)
	// Release the client only after the next trial has a fresh listener.
	if n == 1 {
		relayWrite(t, "ready", nil)
	} else {
		relayWrite(t, fmt.Sprintf("closed-%d", n-1), nil)
	}
	id := "-" + strconv.Itoa(n)
	relayWait(t, "start"+id)
	r.link.enable(true)
	relayWrite(t, "active"+id, nil)

	relayWait(t, "fault"+id)
	before := r.live()
	var pause time.Duration
	var stopKeepalive func() int
	switch fault {
	case "restart", "keepalive":
		// Pin the old authenticated allocation before restarting. A replacement
		// allocation must not redirect these indications to its own socket.
		client := r.client.Load()
		r.close(t)
		socket := r.start(t)
		if fault == "keepalive" {
			if before != 1 || client == nil || !client.IP.IsPrivate() {
				t.Fatal("expected one prior private TURN client")
			}
			stopKeepalive = socket.keepalive(client)
			defer stopKeepalive()
		}
	case "pause":
		pause = 1500 * time.Millisecond
		r.link.pause(pause)
	}
	relayWrite(t, "down"+id, nil)
	relayWait(t, "preclose"+id)
	var attempts int
	if stopKeepalive != nil {
		attempts = stopKeepalive()
	}
	after := r.live()
	// Pion sends a single zero-lifetime refresh on close. Let it through
	// unshaped after recording the last live count on the impaired path.
	r.link.enable(false)
	relayWrite(t, "sampled"+id, nil)
	relayWait(t, "done"+id)
	for end := time.Now().Add(4 * time.Second); r.live() != 0 && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	remaining := r.live()
	r.link.mu.Lock()
	up, down, linkErr := r.link.up, r.link.down, r.link.err
	r.link.mu.Unlock()
	report := map[string]any{
		"trial": n, "delay_ms": r.link.delay.Milliseconds(), "drop_every": r.link.dropEvery, "pause_ms": pause.Milliseconds(),
		"up_packets": up.packets, "up_drops": up.drops, "up_pause_drops": up.pauseDrops,
		"down_packets": down.packets, "down_drops": down.drops, "down_pause_drops": down.pauseDrops,
		"allocations_before": before, "allocations_after": after, "allocations_closed": remaining,
		"allocations_created": r.created.Load(), "allocations_deleted": r.deleted.Load(),
	}
	if stopKeepalive != nil {
		report["keepalive_attempts"] = attempts
	}
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", data)
	relayWrite(t, "relay"+id+".json", data)
	if linkErr != nil {
		t.Error(linkErr)
	}
	if remaining != 0 {
		t.Errorf("%d allocations left after trial %d", remaining, n)
	}
}
