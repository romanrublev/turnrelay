//go:build with_wireguard && with_gvisor && with_quic

package config

import (
	"testing"

	turnrelaybox "github.com/romanrublev/turnrelay/singbox"
	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/json"
)

// Let sing-box decode the exact JSON used by the desktop client without
// starting a TUN device, opening sockets or reaching a provider.
func TestReleaseProfilesDecode(t *testing.T) {
	outbounds := include.OutboundRegistry()
	turnrelaybox.RegisterOutbound(outbounds)
	ctx := box.Context(t.Context(), include.InboundRegistry(), outbounds,
		include.EndpointRegistry(), include.DNSTransportRegistry(),
		include.ServiceRegistry(), include.CertificateProviderRegistry())
	for _, mode := range []string{"wireguard", "exit"} {
		t.Run(mode, func(t *testing.T) {
			p := sampleProfile()
			p.ServerType = mode
			p.Password = "test"
			data, err := Build(p)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := json.UnmarshalExtendedContext[option.Options](ctx, data); err != nil {
				t.Fatalf("sing-box rejected generated profile: %v", err)
			}
		})
	}
}
