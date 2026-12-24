package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func goodCredential() Credential {
	return Credential{Username: "u", Password: "pw", Relays: []string{"relay.test:3478", "[::1]:5349"}}
}

func TestManagerIsolation(t *testing.T) {
	now := time.Now()
	var limited atomic.Int32
	const secret = "private-key"
	c := goodCredential()
	sources := map[string]Fetcher{
		secret: func(context.Context, string) (Credential, error) {
			limited.Add(1)
			return c, fmt.Errorf("%s: %w", secret, ErrRateLimited)
		},
		"backup": func(ctx context.Context, id string) (Credential, error) {
			if id != "backup" {
				t.Error("wrong source")
			}
			return c, nil
		},
		"broken": func(context.Context, string) (Credential, error) { return c, errors.New(secret) },
	}
	m, err := NewManager(sources)
	if err != nil {
		t.Fatal(err)
	}
	clear(sources)
	m.now = func() time.Time { return now }
	for _, id := range []string{secret, secret, "broken", "unknown"} {
		result, err := m.Fetch(t.Context(), id)
		if err == nil || strings.Contains(err.Error(), secret) || result.Password != "" || errors.Is(err, ErrRateLimited) != (id == secret) {
			t.Fatalf("incorrect failure for source: %v", err)
		}
	}
	if limited.Load() != 1 {
		t.Fatal("cooldown ignored")
	}
	got, err := m.Fetch(t.Context(), "backup")
	if err != nil || got.Link != "backup" || !got.FetchedAt.Equal(now) {
		t.Fatalf("backup: %v", err)
	}
	got.Relays[0] = "changed"
	if c.Relays[0] == "changed" {
		t.Fatal("shared relay list")
	}
	now = now.Add(time.Minute)
	_, _ = m.Fetch(t.Context(), secret)
	if limited.Load() != 2 {
		t.Fatal("cooldown never ended")
	}
}

func TestManagerValidation(t *testing.T) {
	for _, sources := range []map[string]Fetcher{nil, {"x": nil}, {"": func(context.Context, string) (Credential, error) { return goodCredential(), nil }}} {
		if _, err := NewManager(sources); err == nil {
			t.Fatal("accepted invalid registry")
		}
	}
	for _, mutate := range []func(*Credential){
		func(c *Credential) { c.Username = "" }, func(c *Credential) { c.Password = "" },
		func(c *Credential) { c.Relays = nil }, func(c *Credential) { c.ExpiresAt = time.Now().Add(-time.Second) },
		func(c *Credential) { c.Relays[1] = "user:secret@relay:5349" }, func(c *Credential) { c.Relays[1] = "relay:0" },
		func(c *Credential) { c.Relays[1] = "u@relay:5349" }, func(c *Credential) { c.Relays[1] = "relay:65536" },
	} {
		c := goodCredential()
		mutate(&c)
		m, err := NewManager(map[string]Fetcher{"one": func(context.Context, string) (Credential, error) { return c, nil }})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = m.Fetch(t.Context(), "one"); !errors.Is(err, ErrInvalidCredential) {
			t.Fatalf("unexpected error: %v", err)
		}
	}
}

func TestManagerCancellation(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	unfreeze := func() { once.Do(func() { close(release) }) }
	defer unfreeze()
	m, err := NewManager(map[string]Fetcher{"slow": func(ctx context.Context, id string) (Credential, error) {
		close(entered)
		<-release
		return goodCredential(), nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := m.Fetch(ctx, "slow"); done <- err }()
	<-entered
	wait, stop := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer stop()
	if _, err = m.Fetch(wait, "slow"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting: %v", err)
	}
	cancel()
	unfreeze()
	if err = <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("ignored late cancel: %v", err)
	}
}

func TestRefreshAt(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct{ lifetime, margin time.Duration }{
		{time.Hour, time.Minute}, {time.Minute, 6 * time.Second},
	} {
		c := Credential{FetchedAt: now, ExpiresAt: now.Add(tc.lifetime)}
		if c.RefreshAt() != c.ExpiresAt.Add(-tc.margin) {
			t.Fatal("wrong refresh margin")
		}
	}
	if !(Credential{}).RefreshAt().IsZero() {
		t.Fatal("static credential scheduled for renewal")
	}
}

func TestManagerInvalidResultIsRedacted(t *testing.T) {
	m, err := NewManager(map[string]Fetcher{
		"one": func(context.Context, string) (Credential, error) {
			return goodCredential(), fmt.Errorf("private response: %w", ErrInvalidCredential)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.Fetch(t.Context(), "one")
	if err != ErrInvalidCredential || got.Password != "" {
		t.Fatal("manager should preserve only the error category")
	}
}
