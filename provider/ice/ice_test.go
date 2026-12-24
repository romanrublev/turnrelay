package ice_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/romanrublev/turnrelay/provider"
	"github.com/romanrublev/turnrelay/provider/ice"
	"github.com/romanrublev/turnrelay/relay"
)

func TestIssuedServer(t *testing.T) {
	var data struct {
		Server ice.Server `json:"turn_server"`
	}
	err := json.Unmarshal([]byte(`{"turn_server":{"username":"u","credential":"p","urls":[
        "stun:ignore.example","turn:udp.example","turn:udp.example:3478?transport=udp",
        "turn:[2001:db8::1]?transport=udp","turn:tcp.example?transport=tcp",
        "turns:secure.example","turns:[::1]:443?transport=tcp","turns:unsupported.example?transport=udp"
    ]}}`), &data)
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Hour)
	for kind, want := range map[relay.Transport][]string{
		relay.TransportUDP: {"udp.example:3478", "[2001:db8::1]:3478"},
		relay.TransportTCP: {"tcp.example:3478"},
		relay.TransportTLS: {"secure.example:5349", "[::1]:443"},
	} {
		got, err := data.Server.ForTransport(kind, expires)
		if err != nil || !slices.Equal(got.Relays, want) || got.RequiredTransport != string(kind) ||
			got.Username != "u" || got.Password != "p" || !got.ExpiresAt.Equal(expires) {
			t.Errorf("wrong credential for %s", kind)
		}
	}
}

func TestRefuseAmbiguousOrMissingTURN(t *testing.T) {
	s := ice.Server{Username: "u", Credential: "secret"}
	expires := time.Now().Add(time.Hour)
	for _, raw := range []string{"stun:x", "turns:x", "turn:x?transport=tcp", "turn:x?transport=udp&transport=tcp", "turn:x?", "turn:x:0",
		"turn://host:3478", "turn:x#private", "turn:x?token=private", "turn:private@host:3478", "turn:2001:db8::1", "turn:x/path"} {
		s.URLs = []string{raw}
		if c, err := s.ForTransport(relay.TransportUDP, expires); err != provider.ErrInvalidCredential || c.Password != "" {
			t.Fatalf("accepted %q", raw)
		}
	}
	s.URLs = []string{"turn:relay.example"}
	for _, expiry := range []time.Time{{}, time.Now().Add(-time.Second)} {
		if _, err := s.ForTransport(relay.TransportUDP, expiry); err != provider.ErrInvalidCredential {
			t.Fatal("missing or stale expiry")
		}
	}
}
