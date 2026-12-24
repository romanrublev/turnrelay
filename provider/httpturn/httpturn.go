// Package httpturn obtains temporary TURN credentials from a trusted HTTPS issuer.
package httpturn

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/romanrublev/turnrelay/provider"
)

const (
	maxBody = 64 << 10
	maxWait = 10 * time.Second
)

// Options binds one fetcher to one issuer and a fixed set of relay addresses.
type Options struct {
	// Endpoint is an absolute HTTPS URL without user info or fragment.
	Endpoint string
	// BearerToken is optional. Keep secrets out of the endpoint URL.
	BearerToken string
	// Client supplies a trusted transport and an optional shorter timeout.
	// Cookies and redirect policies are ignored. Nil uses the default transport.
	Client *http.Client
	// AllowedRelays is a required list of exact host:port strings.
	// The host remains responsible for DNS resolution and network policy.
	AllowedRelays []string
}

// New returns a Fetcher that sends an HTTPS GET without the source ID.
// A 200 response must contain username, password, relays and exactly one of
// expires_at (RFC 3339) or ttl (positive integer seconds from request start).
// Requests have a ten-second limit. Redirects are rejected. HTTP 429 maps
// to provider.ErrRateLimited. The caller owns retry and caching policy.
func New(opts Options) (provider.Fetcher, error) {
	u, err := url.Parse(opts.Endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.Contains(opts.Endpoint, "#") {
		return nil, errors.New("httpturn: invalid HTTPS endpoint")
	}
	if strings.IndexFunc(opts.BearerToken, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
		return nil, errors.New("httpturn: invalid bearer token")
	}
	if len(opts.AllowedRelays) == 0 {
		return nil, errors.New("httpturn: missing relay allowlist")
	}
	allowed := make(map[string]bool, len(opts.AllowedRelays))
	for _, relay := range opts.AllowedRelays {
		if err := provider.ValidateRelay(relay); err != nil {
			return nil, errors.New("httpturn: invalid relay allowlist")
		}
		allowed[relay] = true
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	wait := maxWait
	if opts.Client != nil {
		client.Transport = opts.Client.Transport
		if opts.Client.Timeout > 0 {
			wait = min(wait, opts.Client.Timeout)
		}
	}
	endpoint, token := opts.Endpoint, opts.BearerToken
	return func(ctx context.Context, id string) (provider.Credential, error) {
		ctx, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		start := time.Now()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return provider.Credential{}, provider.ErrFetch
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Cache-Control", "no-store")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err != nil {
			return provider.Credential{}, fetchError(ctx)
		}
		defer resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusTooManyRequests:
			return provider.Credential{}, provider.ErrRateLimited
		case http.StatusOK:
		default:
			return provider.Credential{}, provider.ErrFetch
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		if err != nil || ctx.Err() != nil {
			return provider.Credential{}, fetchError(ctx)
		}
		if len(body) > maxBody {
			return provider.Credential{}, provider.ErrInvalidCredential
		}
		return decode(body, start, id, allowed)
	}, nil
}

// Network and parser errors can contain endpoint URLs or credential data.
func fetchError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return provider.ErrFetch
}

func decode(body []byte, start time.Time, id string, allowed map[string]bool) (provider.Credential, error) {
	var reply struct {
		Username  string         `json:"username"`
		Password  string         `json:"password"`
		Relays    []string       `json:"relays"`
		ExpiresAt jsontext.Value `json:"expires_at"`
		TTL       jsontext.Value `json:"ttl"`
	}
	if err := json.Unmarshal(body, &reply); err != nil || (reply.ExpiresAt == nil) == (reply.TTL == nil) {
		return provider.Credential{}, provider.ErrInvalidCredential
	}
	var expiry time.Time
	if reply.TTL != nil {
		var seconds uint32
		if json.Unmarshal(reply.TTL, &seconds) != nil || seconds == 0 {
			return provider.Credential{}, provider.ErrInvalidCredential
		}
		expiry = start.Add(time.Duration(seconds) * time.Second)
	} else if json.Unmarshal(reply.ExpiresAt, &expiry) != nil || expiry.IsZero() {
		return provider.Credential{}, provider.ErrInvalidCredential
	}
	c := provider.Credential{
		Username: reply.Username, Password: reply.Password, Relays: reply.Relays,
		Link: id, FetchedAt: start, ExpiresAt: expiry,
	}
	if err := c.Validate(time.Now()); err != nil {
		return provider.Credential{}, err
	}
	for _, relay := range c.Relays {
		if !allowed[relay] {
			return provider.Credential{}, provider.ErrInvalidCredential
		}
	}
	return c, nil
}
