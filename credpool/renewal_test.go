package credpool

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/romanrublev/turnrelay/provider"
)

func TestRenewalSharedSlot(t *testing.T) {
	o := opts()
	now := time.Now()
	o.Now = func() time.Time { return now }
	var calls atomic.Int32
	p := New(func(context.Context, string) (provider.Credential, error) {
		calls.Add(1)
		return provider.Credential{Relays: []string{"relay.test:3478"}, ExpiresAt: now.Add(time.Minute)}, nil
	}, o)
	first, err := p.Acquire(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	second, err := p.Acquire(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(54 * time.Second)
	results := make(chan error, 2)
	for _, lease := range []*Lease{first, second} {
		go func() { results <- p.Refresh(t.Context(), lease) }()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	next, err := p.Acquire(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	p.Release(first)
	p.Release(second)
	if calls.Load() != 2 || next.s == first.s || p.Stats().Active != 1 {
		t.Fatalf("calls=%d stats=%+v", calls.Load(), p.Stats())
	}
	p.Release(next)
}

func TestRejectStaleCredential(t *testing.T) {
	o := opts()
	now := time.Now()
	o.Now = func() time.Time { return now }
	p := New(func(context.Context, string) (provider.Credential, error) {
		return provider.Credential{FetchedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Second)}, nil
	}, o)
	if _, err := p.Acquire(t.Context(), 0); !errors.Is(err, provider.ErrInvalidCredential) || p.Stats().Slots != 0 {
		t.Fatalf("unexpected result: %v %+v", err, p.Stats())
	}
}

func TestShortLeaseSpacing(t *testing.T) {
	for _, custom := range []bool{false, true} {
		o := opts()
		now := time.Now()
		o.Now = func() time.Time { return now }
		if custom {
			o.CooldownMin = 3 * time.Second
			o.CooldownMax = 3 * time.Second
		}
		var slept time.Duration
		o.Sleep = func(ctx context.Context, d time.Duration) error {
			slept += d
			now = now.Add(d)
			return nil
		}
		p := New(func(context.Context, string) (provider.Credential, error) {
			return provider.Credential{Relays: []string{"relay.test:3478"}, ExpiresAt: now.Add(2 * time.Second)}, nil
		}, o)
		lease, err := p.Acquire(t.Context(), 0)
		if err != nil {
			t.Fatal(err)
		}
		now = lease.Cred.RefreshAt()
		if err := p.Refresh(t.Context(), lease); err != nil {
			t.Fatal(err)
		}
		want := time.Duration(0)
		if custom {
			want = 1200 * time.Millisecond
		}
		if slept != want {
			t.Fatalf("custom=%v waited %s instead of %s", custom, slept, want)
		}
		p.Release(lease)
	}
}

func TestRenewalRejectsCachedExpiry(t *testing.T) {
	o := opts()
	now := time.Now()
	o.Now = func() time.Time { return now }
	end := now.Add(time.Minute)
	p := New(func(context.Context, string) (provider.Credential, error) {
		return provider.Credential{Username: "user", Password: "secret", Relays: []string{"relay.test:3478"}, ExpiresAt: end}, nil
	}, o)
	lease, err := p.Acquire(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	now = lease.Cred.RefreshAt()
	if err := p.Refresh(t.Context(), lease); !errors.Is(err, provider.ErrInvalidCredential) {
		t.Fatalf("cached response: %v", err)
	}
	if p.Stats().Active != 1 {
		t.Fatal("discarded live allocation")
	}
	end = now.Add(time.Minute)
	if err := p.Refresh(t.Context(), lease); err != nil {
		t.Fatal(err)
	}
	p.Release(lease)
}
