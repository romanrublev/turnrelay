package provider

import (
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// Validate checks a credential snapshot at now, without resolving any names.
// The caller still decides which relay destinations are authorized.
func (c Credential) Validate(now time.Time) error {
	if strings.TrimSpace(c.Username) == "" || strings.TrimSpace(c.Password) == "" || len(c.Relays) == 0 || c.FetchedAt.After(now) {
		return ErrInvalidCredential
	}
	switch c.RequiredTransport {
	case "", "udp", "tcp", "tls":
	default:
		return ErrInvalidCredential
	}
	if at := c.RefreshAt(); !at.IsZero() && !now.Before(at) {
		return ErrInvalidCredential
	}
	for _, addr := range c.Relays {
		if err := ValidateRelay(addr); err != nil {
			return err
		}
	}
	return nil
}

// ValidateRelay accepts a DNS host, IPv4 address or bracketed IPv6 address
// with an explicit nonzero port. It never includes the input in an error.
func ValidateRelay(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	n, parseErr := strconv.ParseUint(port, 10, 16)
	if err != nil || parseErr != nil || n == 0 || host == "" {
		return ErrInvalidCredential
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" || ip.Is6() != strings.HasPrefix(addr, "[") {
			return ErrInvalidCredential
		}
		return nil
	}
	host = strings.TrimSuffix(host, ".")
	if len(host) > 253 || strings.HasPrefix(addr, "[") || strings.Trim(host, "0123456789.") == "" {
		return ErrInvalidCredential
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return ErrInvalidCredential
		}
		for _, ch := range label {
			if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-') {
				return ErrInvalidCredential
			}
		}
	}
	return nil
}
