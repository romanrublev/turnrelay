// Package credpool leases credentials to TURN workers and coordinates refreshes.
// Policy follows anton48/vk-turn-proxy-ios pkg/proxy/credpool.go (GPL-3.0).
package credpool

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/romanrublev/turnrelay/provider"
	"github.com/romanrublev/turnrelay/relay"
)

type Fetcher = provider.Fetcher

// ErrRelayCooling is returned by Acquire when the only relays it can reach are
// on a degraded cooldown (set via FailedRelay). It is retryable: the caller
// should back off and try again once a cooldown expires, rather than spin up a
// fresh VK call join for another equally lossy relay.
var ErrRelayCooling = errors.New("credpool: all reachable relays cooling down")

type Options struct {
	Links           []string
	ConnsPerSlot    int
	TTL             time.Duration
	Margin          time.Duration
	CooldownMin     time.Duration
	CooldownMax     time.Duration
	RefreshCooldown time.Duration
	// RelayCooldown is how long a relay reported degraded via FailedRelay is
	// avoided. VK hands only 1-2 relays per credential, so a lossy relay
	// effectively poisons its credential; the cooldown is keyed by relay URL
	// and outlives a re-fetch, so a fresh credential that returns the same
	// bad relay IP is skipped too.
	RelayCooldown time.Duration
	Now           func() time.Time
	Sleep         func(context.Context, time.Duration) error
	Logf          func(string, ...any)
}

func (o *Options) defaults() {
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	if o.ConnsPerSlot <= 0 {
		// VK's quota is ~20 allocations per credential; 18 leaves a small
		// margin so a race or a not-yet-expired allocation from a previous
		// run does not push the last worker in a slot straight into a 486.
		o.ConnsPerSlot = 18
	}
	if o.TTL <= 0 {
		o.TTL = 10 * time.Minute
	}
	if o.Margin <= 0 {
		o.Margin = time.Minute
	}
	if o.Margin >= o.TTL {
		// expired() treats a credential as usable for TTL-Margin; a margin
		// at or above the TTL would make every credential expire the
		// moment it was fetched and the pool would re-fetch in a loop.
		o.Logf("credpool: margin %v is not below ttl %v, using %v", o.Margin, o.TTL, o.TTL/10)
		o.Margin = o.TTL / 10
	}
	if o.CooldownMin == 0 && o.CooldownMax == 0 {
		o.CooldownMin, o.CooldownMax = 3*time.Second, 6*time.Second
	}
	if o.RefreshCooldown == 0 {
		o.RefreshCooldown = time.Minute
	}
	if o.RelayCooldown == 0 {
		o.RelayCooldown = 5 * time.Minute
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Sleep == nil {
		o.Sleep = func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		}
	}
}

type Lease struct {
	Cred  provider.Credential
	Slot  int
	Index int

	// s is the exact slot object this lease was issued against. Release
	// and Failed always act on it directly rather than looking p.slots[Slot]
	// back up by number: fetchInto can replace whatever *slot currently
	// sits at that numeric id (a saturated or invalidated slot is refreshed
	// in place once it becomes safe to do so), and a stale lease must never
	// be able to mutate the new occupant of its old id.
	s *slot
}

type slot struct {
	cred      provider.Credential
	valid     bool
	saturated bool
	active    map[int]bool // index -> in use
	confirmed bool         // at least one allocation succeeded with this credential
}

type Stats struct {
	Slots              int
	Active             int
	LastError          string
	RefreshPausedUntil time.Time
}

type Pool struct {
	fetch Fetcher
	o     Options

	mu             sync.Mutex
	slots          map[int]*slot
	badRelays      map[string]time.Time // relay URL -> cooldown expiry
	defaultSpacing bool
	fetchGate      chan struct{} // one fetch at a time
	lastFetch      time.Time
	pausedUntil    time.Time
	lastErr        error
}

func New(f Fetcher, o Options) *Pool {
	defaultSpacing := o.CooldownMin == 0 && o.CooldownMax == 0
	o.defaults()
	return &Pool{defaultSpacing: defaultSpacing, fetchGate: make(chan struct{}, 1), fetch: f, o: o, slots: map[int]*slot{}, badRelays: map[string]time.Time{}}
}

func (p *Pool) linkFor(s int) string { return p.o.Links[s%len(p.o.Links)] }

// New leases stop at the earlier of the pool cutoff and the source's renewal time.
func (p *Pool) expired(s *slot) bool {
	now := p.o.Now()
	if at := s.cred.RefreshAt(); !at.IsZero() && !now.Before(at) {
		return true
	}
	return !now.Before(s.cred.FetchedAt.Add(p.o.TTL - p.o.Margin))
}

// usable reports whether s can issue a lease right now. Besides validity,
// quota and expiry it requires a free index whose relay is not on a degraded
// cooldown: a slot whose only free relays are cooling cannot serve a worker, so
// Acquire must move on to another link rather than treat it as ready. With no
// cooled relays this reduces to "valid, unsaturated, unexpired, not full",
// unchanged from before. p.mu must be held (freeLiveIndex reads badRelays).
func (p *Pool) usable(s *slot) bool {
	if s == nil || !s.valid || s.saturated || p.expired(s) {
		return false
	}
	_, ok := p.freeLiveIndex(s)
	return ok
}

// relayCooling reports whether url is currently on a degraded-relay cooldown,
// clearing an expired entry as a side effect. p.mu must be held.
func (p *Pool) relayCooling(url string) bool {
	if url == "" {
		return false
	}
	until, ok := p.badRelays[url]
	if !ok {
		return false
	}
	if !p.o.Now().Before(until) {
		delete(p.badRelays, url)
		return false
	}
	return true
}

// freeLiveIndex returns a free index in s whose relay is not cooling down, and
// whether one exists. Indices map to relays as Relay(i)=Relays[i%N], so with a
// short relay list some free indices may all point at a cooling relay while a
// live one is fully in use; then no live index is free and the caller moves on
// to another slot. p.mu must be held.
func (p *Pool) freeLiveIndex(s *slot) (int, bool) {
	for i := 0; i < p.o.ConnsPerSlot; i++ {
		if s.active[i] {
			continue
		}
		if p.relayCooling(s.cred.Relay(i)) {
			continue
		}
		return i, true
	}
	return 0, false
}

// lease issues a lease on the first free index of s whose relay is not cooling,
// or nil when none is available. With no cooling relays this is the first free
// index, unchanged from before. p.mu must be held.
func (p *Pool) lease(id int, s *slot) *Lease {
	if i, ok := p.freeLiveIndex(s); ok {
		s.active[i] = true
		return &Lease{Cred: s.cred, Slot: id, Index: i, s: s}
	}
	return nil
}

// borrow returns a lease from any currently usable slot. p.mu must be held.
func (p *Pool) borrow() (*Lease, bool) {
	for id, s := range p.slots {
		if p.usable(s) {
			if l := p.lease(id, s); l != nil {
				return l, true
			}
		}
	}
	return nil, false
}

func (p *Pool) Acquire(ctx context.Context, worker int) (*Lease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	own := worker / p.o.ConnsPerSlot
	fetched := false
	for {
		p.mu.Lock()
		ownSlot := p.slots[own]
		if p.usable(ownSlot) {
			if l := p.lease(own, ownSlot); l != nil {
				p.mu.Unlock()
				return l, nil
			}
			// The slot is otherwise usable but can only offer a cooling
			// relay right now; fall through to borrow or fetch a fresh link.
		}
		paused := p.o.Now().Before(p.pausedUntil)
		// Borrow spare capacity from another slot when this worker's own
		// slot exists but has degraded (saturated, invalidated, or
		// expired), or when a rate limit cooldown is blocking new fetches
		// entirely: either way, another slot with room beats waiting.
		// A worker whose own slot was never established (map key absent)
		// and no rate limit is active instead goes straight to fetching its
		// own, so a freshly-needed slot gets its own credential and Link
		// rotation instead of silently sharing another slot's quota.
		if ownSlot != nil || paused {
			if l, ok := p.borrow(); ok {
				p.mu.Unlock()
				return l, nil
			}
		}
		if paused {
			until := p.pausedUntil
			p.mu.Unlock()
			return nil, fmt.Errorf("credpool: rate limit cooldown until %s: %w", until.Format(time.Kitchen), provider.ErrRateLimited)
		}
		p.mu.Unlock()
		if fetched {
			// We already fetched a fresh credential this call and still cannot
			// lease, and no rate limit is blocking us: the relays we can reach are
			// all on a degraded cooldown. Fetching yet another credential would
			// be a new anonymous call join every few seconds (a ban footprint)
			// for a relay that is just as likely to be cooling. Surface a
			// retryable error so the worker backs off and a cooldown expires
			// before the next attempt.
			return nil, ErrRelayCooling
		}
		if err := p.fetchInto(ctx, own, nil); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// The fetch itself failed (rate limit, quota, network...); before
			// surfacing that, see whether another slot became usable while
			// we were trying (e.g. a concurrent fetch on another worker's
			// slot landed in the meantime).
			p.mu.Lock()
			if l, ok := p.borrow(); ok {
				p.mu.Unlock()
				return l, nil
			}
			p.mu.Unlock()
			return nil, err
		}
		fetched = true
	}
}

// Refresh prepares a replacement for a due lease without releasing it.
// Concurrent refreshes of one generation share the existing fetch gate.
func (p *Pool) Refresh(ctx context.Context, l *Lease) error {
	if l == nil || l.s == nil {
		return nil
	}
	return p.fetchInto(ctx, l.Slot, l.s)
}

func (p *Pool) fetchInto(ctx context.Context, id int, expected *slot) error {
	select {
	case p.fetchGate <- struct{}{}:
		defer func() { <-p.fetchGate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p.mu.Lock()
	if expected != nil && (p.slots[id] != expected || !p.expired(expected)) {
		p.mu.Unlock()
		return nil
	}
	if p.o.Now().Before(p.pausedUntil) {
		// A rate limit landed while we waited for fetchGate; do not pile a
		// second attempt onto it.
		until := p.pausedUntil
		p.mu.Unlock()
		return fmt.Errorf("credpool: rate limit cooldown until %s: %w", until.Format(time.Kitchen), provider.ErrRateLimited)
	}
	for {
		s := p.slots[id]
		if p.usable(s) { // someone already fetched a slot we can use while we waited for fetchGate
			p.mu.Unlock()
			return nil
		}
		if s == nil || !s.valid || p.expired(s) {
			break // id is free to (re)fetch into: absent, invalidated, or expired
		}
		// s exists, is valid and unexpired: saturated or simply full. It
		// must not be overwritten, so try the next id.
		id++
	}
	p.mu.Unlock()
	if !p.lastFetch.IsZero() {
		wait := p.o.CooldownMin
		if p.o.CooldownMax > p.o.CooldownMin {
			wait += time.Duration(rand.Int64N(int64(p.o.CooldownMax - p.o.CooldownMin)))
		}
		// Do not let the default jitter consume a short lease's entire
		// renewal window. Explicit spacing and rate limits still apply.
		if expected != nil && p.defaultSpacing && !expected.cred.ExpiresAt.IsZero() {
			wait = time.Second
		}
		if rem := wait - p.o.Now().Sub(p.lastFetch); rem > 0 {
			if err := p.o.Sleep(ctx, rem); err != nil {
				return err
			}
		}
	}
	cred, err := p.fetch(ctx, p.linkFor(id))
	p.lastFetch = p.o.Now()
	if err == nil {
		err = ctx.Err()
	}
	if cred.FetchedAt.IsZero() {
		cred.FetchedAt = p.lastFetch
	}
	if at := cred.RefreshAt(); err == nil && !at.IsZero() && (!p.lastFetch.Before(at) || cred.FetchedAt.After(p.lastFetch)) {
		err = provider.ErrInvalidCredential
	}
	p.mu.Lock()
	// A cached response with an unchanged expiry can appear fresh when
	// stamped with a later FetchedAt. Keep serving the old allocation.
	if old := p.slots[id]; err == nil && old != nil && !old.cred.ExpiresAt.IsZero() &&
		!p.lastFetch.Before(old.cred.RefreshAt()) && !cred.ExpiresAt.IsZero() && !cred.ExpiresAt.After(old.cred.ExpiresAt) {
		err = provider.ErrInvalidCredential
	}
	if err != nil {
		p.lastErr = err
		if errors.Is(err, provider.ErrRateLimited) {
			p.pausedUntil = p.o.Now().Add(p.o.RefreshCooldown)
		}
		p.mu.Unlock()
		return err
	}
	p.slots[id] = &slot{cred: cred, valid: true, active: map[int]bool{}}
	p.mu.Unlock()
	p.o.Logf("credpool: slot %d refreshed (%d relays)", id, len(cred.Relays))
	return nil
}

func (p *Pool) Release(l *Lease) {
	if l == nil || l.s == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(l.s.active, l.Index)
}

// Failed records why the allocation made with l did not work, then releases it.
func (p *Pool) Failed(l *Lease, err error) {
	if l == nil || l.s == nil {
		return
	}
	reason := ""
	p.mu.Lock()
	switch {
	case relay.IsQuotaError(err):
		l.s.saturated = true
		reason = "at quota"
	case relay.IsAuthError(err):
		l.s.valid = false
		reason = "invalidated"
	}
	p.lastErr = err
	delete(l.s.active, l.Index)
	p.mu.Unlock()
	if reason != "" {
		p.o.Logf("credpool: slot %d %s", l.Slot, reason)
	}
}

// FailedRelay marks the specific relay this lease rode as degraded (lossy or
// slow) so the pool avoids it for RelayCooldown, then releases the lease.
// Unlike Failed, which acts on the whole credential for a quota (486) or auth
// error, this targets one relay URL: it is the health-based worker pool's lever
// for retiring a relay that answers yet drops or delays traffic, which the
// credential-level signals never catch. With VK handing only 1-2 relays per
// credential, cooling the relay usually makes its slot unusable, so the worker
// re-acquires from a different link.
func (p *Pool) FailedRelay(l *Lease) {
	if l == nil || l.s == nil {
		return
	}
	url := l.Cred.Relay(l.Index)
	p.mu.Lock()
	if url != "" {
		p.badRelays[url] = p.o.Now().Add(p.o.RelayCooldown)
	}
	delete(l.s.active, l.Index)
	p.mu.Unlock()
	if url != "" {
		p.o.Logf("credpool: relay cooled for %v", p.o.RelayCooldown)
	}
}

func (p *Pool) Stats() Stats {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := Stats{Slots: len(p.slots), RefreshPausedUntil: p.pausedUntil}
	for _, s := range p.slots {
		st.Active += len(s.active)
	}
	if p.lastErr != nil {
		st.LastError = p.lastErr.Error()
	}
	return st
}
