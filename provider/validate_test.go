package provider

import (
	"strings"
	"testing"
	"time"
)

func TestValidateRelay(t *testing.T) {
	for _, addr := range []string{"localhost:3478", "a-1.b.example.:5349", "[2001:db8::1]:65535", "127.0.0.1:1"} {
		if err := ValidateRelay(addr); err != nil {
			t.Errorf("rejected %q", addr)
		}
	}
	for _, addr := range []string{"", ":3478", "host", "a:0", "host:65536", "host:-1", "host:tcp", "user@host:80", "turn:host:80", "host\n:80", "h\\x:80", "host..name:443", "-x:1", "x-:1", "999.0.0.1:1", "[::1%lo]:80", "[host]:443", "[127.0.0.1]:443", strings.Repeat("a", 64) + ":80"} {
		if err := ValidateRelay(addr); err != ErrInvalidCredential {
			t.Errorf("accepted %q or returned unsafe error", addr)
		}
	}
}

func TestCredentialValidate(t *testing.T) {
	now := time.Now()
	c := goodCredential()
	c.FetchedAt, c.ExpiresAt = now, now.Add(time.Minute)
	if c.Validate(now) != nil || c.Validate(now.Add(-time.Second)) != ErrInvalidCredential || c.Validate(c.RefreshAt()) != ErrInvalidCredential {
		t.Error("credential validity window")
	}
}
