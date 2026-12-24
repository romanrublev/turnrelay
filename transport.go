package turnrelay

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/romanrublev/turnrelay/credpool"
	"github.com/romanrublev/turnrelay/mux"
	"github.com/romanrublev/turnrelay/provider/static"
	"github.com/romanrublev/turnrelay/relay"
)

// TURNTransport selects the client-to-TURN leg. The peer leg remains UDP.
type TURNTransport = relay.Transport
type TLSOptions = relay.TLSOptions

const (
	TransportUDP = relay.TransportUDP
	TransportTCP = relay.TransportTCP
	TransportTLS = relay.TransportTLS
)

// TURNEndpoint is one fallback with static credentials or a host source.
// Transport is required, even when the primary uses the default UDP.
type TURNEndpoint struct {
	Server    string        `json:"server"`
	Username  string        `json:"username"`
	Password  string        `json:"password"`
	Transport TURNTransport `json:"transport"`
	TLS       *TLSOptions   `json:"tls,omitempty"`
	// Source selects a named Config.Fetcher source instead of static fields.
	Source string `json:"source,omitempty"`
}

func (e TURNEndpoint) validateStatic() error {
	host, port, err := net.SplitHostPort(e.Server)
	n, parseErr := strconv.ParseUint(port, 10, 16)
	if err != nil || host == "" || parseErr != nil || n == 0 {
		return errors.New("turnrelay: expected TURN host and nonzero port")
	}
	if e.Username == "" || e.Password == "" {
		return errors.New("turnrelay: missing static TURN credentials")
	}
	return nil
}

func (cfg Config) turnPlan() (mux.TURNPlan, []*credpool.Pool, error) {
	primary := TURNEndpoint{Server: cfg.TURNServer, Username: cfg.TURNUsername, Password: cfg.TURNPassword, Transport: cfg.TURNTransport, TLS: cfg.TURNTLS}
	if primary.Transport != "" && cfg.TURNUDP != nil {
		return mux.TURNPlan{}, nil, errors.New("turnrelay: specify only one of TURNUDP and TURNTransport")
	}
	if primary.Transport == "" {
		primary.Transport = TransportUDP
		if cfg.TURNUDP != nil && !*cfg.TURNUDP {
			primary.Transport = TransportTCP
		}
	}
	var pools []*credpool.Pool
	var routes []mux.TURNRoute
	for i, e := range append([]TURNEndpoint{primary}, cfg.TURNFallbacks...) {
		links := []string{"static"}
		fetcher := static.New(e.Server, e.Username, e.Password)
		if e.Source != "" {
			if cfg.Fetcher == nil || e.Server != "" || e.Username != "" || e.Password != "" {
				return mux.TURNPlan{}, nil, fmt.Errorf("TURN route %d: source requires Fetcher and no static fields", i)
			}
			links, fetcher = []string{e.Source}, cfg.Fetcher
		} else if i == 0 && cfg.Fetcher != nil {
			if e.Server != "" || e.Username != "" || e.Password != "" || cfg.Provider != "" {
				return mux.TURNPlan{}, nil, errors.New("turnrelay: cannot mix static credentials and Fetcher on primary")
			}
			links = append([]string(nil), cfg.Sources...)
			if len(links) == 0 {
				links = []string{"default"}
			}
			for _, id := range links {
				if id == "" {
					return mux.TURNPlan{}, nil, errors.New("turnrelay: empty credential source")
				}
			}
			fetcher = cfg.Fetcher
		} else {
			if i == 0 && len(cfg.Sources) != 0 {
				return mux.TURNPlan{}, nil, errors.New("turnrelay: Sources require a Fetcher")
			}
			if err := e.validateStatic(); err != nil {
				return mux.TURNPlan{}, nil, fmt.Errorf("TURN route %d: %w", i, err)
			}
		}
		pool := credpool.New(fetcher, credpool.Options{Links: links, Logf: cfg.Logf, TTL: 8 * time.Hour, Margin: 30 * time.Minute})
		pools = append(pools, pool)
		routes = append(routes, mux.TURNRoute{Creds: pool, Transport: e.Transport, TLS: e.TLS})
	}
	plan, err := mux.NewTURNPlan(routes, cfg.TURNConnectTimeout, cfg.AllowInsecureFallback)
	return plan, pools, err
}
