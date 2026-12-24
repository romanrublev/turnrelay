// Package provider defines what a credential source hands to the pool.
package provider

import (
	"context"
	"errors"
	"time"
)

type Credential struct {
	Username  string
	Password  string
	Relays    []string // host:port endpoints for the selected transport
	Link      string   // provider-specific source id (e.g. "static")
	FetchedAt time.Time
	// ExpiresAt opts into automatic renewal. Zero keeps the legacy cache policy.
	ExpiresAt time.Time
	// RequiredTransport binds a credential to "udp", "tcp" or "tls".
	// Empty leaves the choice to the configured route.
	RequiredTransport string
}

// RefreshAt leaves ten percent of the issued lifetime, up to one minute,
// for a new allocation. A zero expiry disables automatic renewal.
func (c Credential) RefreshAt() time.Time {
	if c.ExpiresAt.IsZero() || c.FetchedAt.IsZero() || !c.ExpiresAt.After(c.FetchedAt) {
		return c.ExpiresAt
	}
	return c.ExpiresAt.Add(-min(time.Minute, c.ExpiresAt.Sub(c.FetchedAt)/10))
}

func (c Credential) Relay(i int) string {
	if len(c.Relays) == 0 {
		return ""
	}
	return c.Relays[i%len(c.Relays)]
}

type Fetcher func(ctx context.Context, link string) (Credential, error)

// ErrRateLimited asks the pool to pause credential refreshes. Do not
// include credentials, source identifiers or tokens in provider errors.
var ErrRateLimited = errors.New("provider: refresh rate limited")
