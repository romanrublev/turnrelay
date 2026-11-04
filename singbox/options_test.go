package singbox

import (
	"encoding/json"
	"testing"

	"github.com/romanrublev/turnrelay"
)

func TestOptionsToConfigDefaults(t *testing.T) {
	var o TurnrelayOutboundOptions
	if err := json.Unmarshal([]byte(`{"turn_server":"127.0.0.1:3478","turn_username":"u","turn_password":"p","server":"203.0.113.5","server_port":56004,"udp":false}`), &o); err != nil {
		t.Fatal(err)
	}
	cfg, err := o.toConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.String() != "203.0.113.5:56004" || cfg.Connections != 0 || cfg.Mode != "" || cfg.TURNUDP == nil || *cfg.TURNUDP {
		t.Fatal("incorrect config mapping")
	}
	d, err := turnrelay.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
}

func TestRejectLegacyOptions(t *testing.T) {
	for _, o := range []TurnrelayOutboundOptions{{Provider: "vk"}, {CallLink: "legacy"}, {Captcha: "fail"}, {ServerType: ServerTypeExit}} {
		if _, err := o.toConfig(); err == nil {
			t.Fatal("legacy profile must request migration")
		}
	}
}

func TestOptionsToConfigRejectsNonIPServer(t *testing.T) {
	const raw = `{"server": "vps.example.com", "server_port": 56004}`
	var o TurnrelayOutboundOptions
	if err := json.Unmarshal([]byte(raw), &o); err != nil {
		t.Fatal(err)
	}
	if _, err := o.toConfig(); err == nil {
		t.Fatal("a non-IP server must be rejected")
	}
}

func TestOptionsServerFingerprint(t *testing.T) {
	fp := "aa" + "bb" + "cc" + "dd" // build a 64-hex string
	for len(fp) < 64 {
		fp += "ee"
	}
	raw := `{"server":"203.0.113.5","server_port":56004,"server_type":"exit","password":"p","server_fingerprint":"` + fp + `"}`
	var o TurnrelayOutboundOptions
	if err := json.Unmarshal([]byte(raw), &o); err != nil {
		t.Fatal(err)
	}
	cfg, err := o.toConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.ServerFingerprint) != 32 {
		t.Fatalf("fingerprint len=%d, want 32", len(cfg.ServerFingerprint))
	}

	// A malformed fingerprint is rejected, not silently ignored.
	bad := `{"server":"203.0.113.5","server_port":56004,"server_fingerprint":"xyz"}`
	var o2 TurnrelayOutboundOptions
	_ = json.Unmarshal([]byte(bad), &o2)
	if _, err := o2.toConfig(); err == nil {
		t.Fatal("bad server_fingerprint accepted")
	}
}
