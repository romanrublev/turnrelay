package main

import (
	"net"

	"github.com/pion/logging"
	"github.com/pion/turn/v5"
	"github.com/romanrublev/turnrelay"
)

const loopback = "127.0.0.1:0"

// Bind an ephemeral port on the first start. Reuse that address after restart.
func listenTURN(cfg *turnrelay.Config) (*turn.Server, error) {
	pc, err := net.ListenPacket("udp4", cfg.TURNServer)
	if err != nil {
		return nil, err
	}
	cfg.TURNServer = pc.LocalAddr().String()
	const realm = "turnrelay.test"
	user := cfg.TURNUsername
	key := turn.GenerateAuthKey(user, realm, cfg.TURNPassword)
	server, err := turn.NewServer(turn.ServerConfig{
		Realm:         realm,
		LoggerFactory: logging.NewDefaultLoggerFactory(),
		AuthHandler: func(r *turn.RequestAttributes) (string, []byte, bool) {
			return user, key, r.Username == user && r.Realm == realm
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
	return server, nil
}
