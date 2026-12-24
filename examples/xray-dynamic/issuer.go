package main

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"

	"github.com/pion/logging"
	"github.com/pion/turn/v5"
	"github.com/romanrublev/turnrelay/provider"
	"github.com/romanrublev/turnrelay/provider/httpturn"
)

const loopback = "127.0.0.1:0"

// Each listener accepts just one account. Reusing the old password on a
// new address must fail, even though all three listeners use the same realm.
type account struct {
	Username string   `json:"username"`
	Password string   `json:"password"`
	Relays   []string `json:"relays"`
	TTL      int      `json:"ttl"`
	server   *turn.Server
}

func localTURN(ttl int) (*account, error) {
	pc, err := net.ListenPacket("udp4", loopback)
	if err != nil {
		return nil, err
	}
	a := &account{Username: rand.Text(), Password: rand.Text(), Relays: []string{pc.LocalAddr().String()}, TTL: ttl}
	const realm = "turnrelay.test"
	key := turn.GenerateAuthKey(a.Username, realm, a.Password)
	a.server, err = turn.NewServer(turn.ServerConfig{
		Realm: realm, LoggerFactory: logging.NewDefaultLoggerFactory(),
		AuthHandler: func(r *turn.RequestAttributes) (string, []byte, bool) {
			return a.Username, key, r.Username == a.Username && r.Realm == realm
		},
		PacketConnConfigs: []turn.PacketConnConfig{{
			PacketConn: pc,
			RelayAddressGenerator: &turn.RelayAddressGeneratorStatic{
				RelayAddress: net.ParseIP("127.0.0.1"), Address: "127.0.0.1",
			},
			PermissionHandler: func(_ net.Addr, ip net.IP) bool { return ip.IsLoopback() },
		}},
	})
	if err != nil {
		pc.Close()
		return nil, err
	}
	return a, nil
}

// Issue two short leases, then rate-limit the primary and let the other
// source serve the backup. In a real host these are trusted HTTPS endpoints.
type issuer struct {
	routes          [3]*account
	token           string
	primary, backup atomic.Int32
}

func (i *issuer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+i.token {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var index int
	switch r.URL.Path {
	case "/primary":
		index = int(i.primary.Add(1)) - 1
		if index >= 2 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
	case "/backup":
		index = 2
		i.backup.Add(1)
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(i.routes[index])
}

func (i *issuer) manager(service *httptest.Server) (*provider.Manager, error) {
	sources := map[string]provider.Fetcher{}
	for name, allowed := range map[string][]string{
		"primary": {i.routes[0].Relays[0], i.routes[1].Relays[0]},
		"backup":  {i.routes[2].Relays[0]},
	} {
		fetch, err := httpturn.New(httpturn.Options{
			Endpoint: service.URL + "/" + name, Client: service.Client(),
			BearerToken: i.token, AllowedRelays: allowed,
		})
		if err != nil {
			return nil, fmt.Errorf("configure %s: %w", name, err)
		}
		sources[name] = fetch
	}
	return provider.NewManager(sources)
}
