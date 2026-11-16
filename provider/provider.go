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
	Relays    []string // host:port; TCP-only entries are dropped by providers
	Link      string   // provider-specific source id (e.g. "static")
	FetchedAt time.Time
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
