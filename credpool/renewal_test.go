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
