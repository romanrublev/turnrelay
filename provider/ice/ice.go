// Package ice adapts TURN servers issued by a trusted WebRTC application.
// It does not sign in, join calls, perform discovery or make network requests.
package ice

import (
	"strings"
	"time"

	"github.com/romanrublev/turnrelay/provider"
	"github.com/romanrublev/turnrelay/relay"
)

// Server is the password-based subset of an ICE server with a URL list.
// The host authorizes the URLs and supplies the expiry from its issuer.
type Server struct {
	Username   string   `json:"username"`
	Credential string   `json:"credential"`
	URLs       []string `json:"urls"`
}

// ForTransport selects an ordered set of TURN endpoints for one route.
// STUN and other transports are skipped. A turns URI always requires TLS.
// No usable endpoint or a missing expiry gives ErrInvalidCredential.
func (s Server) ForTransport(transport relay.Transport, expiresAt time.Time) (provider.Credential, error) {
	if transport == "" || expiresAt.IsZero() {
		return provider.Credential{}, provider.ErrInvalidCredential
	}
	now := time.Now()
	c := provider.Credential{
		Username: s.Username, Password: s.Credential, FetchedAt: now, ExpiresAt: expiresAt,
		RequiredTransport: string(transport),
	}
	seen := make(map[string]bool)
	for _, raw := range s.URLs {
		addr, kind := endpoint(raw)
		if kind == transport && !seen[addr] {
			seen[addr] = true
			c.Relays = append(c.Relays, addr)
		}
	}
	if err := c.Validate(now); err != nil {
		return provider.Credential{}, err
	}
	return c, nil
}

// Parse only the supported RFC 7065 forms. Never discard arbitrary query
// options, userinfo or fragments to turn a malformed URI into a usable one.
func endpoint(raw string) (string, relay.Transport) {
	scheme, rest, ok := strings.Cut(raw, ":")
	if !ok {
		return "", ""
	}
	host, query, hasQuery := strings.Cut(rest, "?")
	kind, port := relay.TransportUDP, ":3478"
	switch strings.ToLower(scheme) {
	case "turn":
		if hasQuery {
			switch query {
			case "transport=udp":
			case "transport=tcp":
				kind = relay.TransportTCP
			default:
				return "", ""
			}
		}
	case "turns":
		if hasQuery && query != "transport=tcp" {
			return "", ""
		}
		kind, port = relay.TransportTLS, ":5349"
	default:
		return "", ""
	}
	if !strings.Contains(host, ":") || strings.HasSuffix(host, "]") {
		host += port
	}
	if provider.ValidateRelay(host) != nil {
		return "", ""
	}
	return host, kind
}
