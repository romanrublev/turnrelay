package provider

import (
	"context"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	ErrInvalidCredential = errors.New("provider: invalid or stale credential")
	ErrUnknownSource     = errors.New("provider: unknown source")
	ErrFetch             = errors.New("provider: credential request failed")
)

// Manager routes requests to independent host-supplied sources. Share it
// across sessions to serialize requests and respect rate limits per source.
// The lease pool owns caching so an invalidation can obtain a fresh secret.
type Manager struct {
	sources map[string]*source
	now     func() time.Time
}

type source struct {
	fetch       Fetcher
	gate        chan struct{}
	pausedUntil time.Time // protected by gate
}

// NewManager snapshots the mapping. Source IDs must be nonempty.
// Each callback must honor cancellation and return an immutable result.
func NewManager(sources map[string]Fetcher) (*Manager, error) {
	if len(sources) == 0 {
		return nil, ErrUnknownSource
	}
	m := &Manager{sources: make(map[string]*source, len(sources)), now: time.Now}
	for id, f := range sources {
		if strings.TrimSpace(id) == "" || f == nil {
			return nil, ErrUnknownSource
		}
		m.sources[id] = &source{fetch: f, gate: make(chan struct{}, 1)}
	}
	return m, nil
}

// Fetch is a Fetcher. Callback errors are redacted before reaching worker
// logs. A rate limit pauses this source for one minute across all callers.
func (m *Manager) Fetch(ctx context.Context, id string) (Credential, error) {
	s := m.sources[id]
	if s == nil {
		return Credential{}, ErrUnknownSource
	}
	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	case <-ctx.Done():
		return Credential{}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return Credential{}, err
	}
	if m.now().Before(s.pausedUntil) {
		return Credential{}, ErrRateLimited
	}
	c, err := s.fetch(ctx, id)
	now := m.now()
	if errors.Is(err, ErrRateLimited) {
		s.pausedUntil = now.Add(time.Minute)
		return Credential{}, ErrRateLimited
	}
	if ctx.Err() != nil {
		return Credential{}, ctx.Err()
	}
	if err != nil {
		return Credential{}, ErrFetch
	}
	if c.FetchedAt.IsZero() {
		c.FetchedAt = now
	}
	if !valid(c, now) {
		return Credential{}, ErrInvalidCredential
	}
	c.Link = id
	c.Relays = slices.Clone(c.Relays)
	return c, nil
}

func valid(c Credential, now time.Time) bool {
	if c.Username == "" || c.Password == "" || len(c.Relays) == 0 || c.FetchedAt.After(now) {
		return false
	}
	if at := c.RefreshAt(); !at.IsZero() && !now.Before(at) {
		return false
	}
	for _, addr := range c.Relays {
		host, port, err := net.SplitHostPort(addr)
		n, parseErr := strconv.ParseUint(port, 10, 16)
		if err != nil || parseErr != nil || n == 0 || host == "" || strings.ContainsAny(host, "/@?# \t\r\n") {
			return false
		}
	}
	return true
}
