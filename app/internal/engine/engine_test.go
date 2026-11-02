package engine

import (
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/romanrublev/turnrelay/exit"
	"github.com/romanrublev/turnrelay/obfs"
	"github.com/romanrublev/turnrelay/relay/turntest"
	M "github.com/sagernet/sing/common/metadata"
)

// loopbackConfig is a minimal sing-box that needs no VK or root: a mixed
// inbound on an ephemeral port and a direct outbound. It proves Start/Stop.
const loopbackConfig = `{
  "log": {"level":"error"},
  "inbounds":[{"type":"mixed","tag":"in","listen":"127.0.0.1","listen_port":0}],
  "outbounds":[{"type":"direct","tag":"direct"}],
  "route":{"final":"direct"}
}`

func TestEngineStartStop(t *testing.T) {
	e := New()
	if e.Running() {
		t.Fatal("should not be running before start")
	}
	if err := e.Start([]byte(loopbackConfig)); err != nil {
		t.Fatalf("start: %v", err)
	}
	if !e.Running() {
		t.Fatal("should be running after start")
	}
	time.Sleep(50 * time.Millisecond)
	e.Stop()
	if e.Running() {
		t.Fatal("should be stopped after Stop")
	}
	// second Stop is a no-op
	e.Stop()
}

// Exercise the real box manager. A registered outbound can parse correctly
// and still be skipped at startup when the lifecycle interface changes.
func TestEngineOwnsTurnrelay(t *testing.T) {
	relay := turntest.Start(t)
	server, err := exit.Listen(t.Context(), exit.ListenConfig{
		Address: "127.0.0.1:0", Mode: obfs.ModeSRTP, Password: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	port := netip.MustParseAddrPort(server.Addr().String()).Port()
	cfg := fmt.Sprintf(`{
		"log":{"level":"error"},
		"outbounds":[{"type":"turnrelay","tag":"relay","provider":"static",
			"turn_server":%q,"turn_username":%q,"turn_password":%q,
			"server":"127.0.0.1","server_port":%d,"connections":1,
			"server_type":"exit","password":"test"}],
		"route":{"final":"relay"}
	}`, relay.Addr(), relay.Username, relay.Password, port)
	e := New()
	if err := e.Start([]byte(cfg)); err != nil {
		t.Fatal(err)
	}
	defer e.Stop()
	ob, ok := e.instance.Outbound().Outbound("relay")
	if !ok {
		t.Fatal("missing relay outbound")
	}
	pc, err := ob.ListenPacket(t.Context(), M.Socksaddr{})
	if err != nil {
		t.Fatalf("outbound was not started: %v", err)
	}
	defer pc.Close()
	e.Stop()
	if pc, err := ob.ListenPacket(t.Context(), M.Socksaddr{}); err == nil {
		pc.Close()
		t.Fatal("outbound still accepting associations after engine stop")
	}
}
