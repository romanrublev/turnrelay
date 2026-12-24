# Temporary TURN credentials in embedded Go applications

**Unreleased.** Use this checkout for Core and the sing-box adapter.
The Xray adapter can stay on `xray/v0.2.0`. Core v1.1.0 lacks these
renewal APIs. Use keyed literals for `provider.Credential` and
`turnrelay.TURNEndpoint` when upgrading.

Your Go application obtains credentials from an authorized issuer. The
manager selects the callback by name and Core renews the TURN allocation.
This checkout includes no VK Calls login or call-link exchange. A stock
Xray or sing-box binary cannot load a Go callback from JSON.

## Configure two sources

In a separate Go host module, point Core at this checkout. Add the second
replacement only when building with the local sing-box adapter.

```sh
root=/absolute/path/to/turnrelay
go mod edit -replace=github.com/romanrublev/turnrelay="$root"
go mod edit -replace=github.com/romanrublev/turnrelay/singbox="$root/singbox"
```

Add the imports you use, then run `go mod tidy`. The following configuration
expects two independent issuers for TURN over TLS. Pass the paired node's
verified DTLS certificate fingerprint and session password separately.

```go
package host

import (
    "net/netip"

    "github.com/romanrublev/turnrelay"
    "github.com/romanrublev/turnrelay/provider"
)

func config(peer netip.AddrPort, pin []byte, password string,
    primary, backup provider.Fetcher) (turnrelay.Config, error) {
    m, err := provider.NewManager(map[string]provider.Fetcher{
        "primary": primary,
        "backup":  backup,
    })
    if err != nil {
        return turnrelay.Config{}, err
    }
    return turnrelay.Config{
        Server: peer, ServerFingerprint: pin, Password: password,
        Sources: []string{"primary"}, Fetcher: m.Fetch,
        TURNTransport: turnrelay.TransportTLS,
        TURNFallbacks: []turnrelay.TURNEndpoint{
            {Source: "backup", Transport: turnrelay.TransportTLS},
        },
    }, nil
}
```

Each callback takes a context and the source ID. Honor cancellation, check
the issuer and relay endpoints, and return a fresh immutable result. For
example, after your issuer returns an authorized relay and a validity window,
construct the result as follows.

```go
return provider.Credential{
    Username: username, Password: secret, Relays: []string{relayHostPort},
    FetchedAt: issued, ExpiresAt: expires,
}, nil
```

- Use an absolute expiry supplied by the issuer. For cached credentials
  preserve the original fetch time. A zero expiry disables automatic renewal.
- Use `host:port` addresses. For TLS the relay must present a certificate
  valid for that host, subject to the [TLS options](api-v1.md#turn-transport-and-failover).
  The manager checks basic structure and freshness. Endpoint authorization,
  DNS policy and credential storage remain with the host.
- Share the manager across sessions to serialize requests per source.
  It copies the source map and relay lists, sets `Link` to the ID, and
  leaves credential caching to the route pools. It replaces arbitrary callback
  errors with `provider.ErrFetch`. Never log tokens or passwords in callbacks.
- Return or wrap `provider.ErrRateLimited` to pause that source for one
  minute across the manager. Core also pauses new fetches in the affected
  pool. Separate routes have separate pools. Listing more primary IDs in
  `Sources` distributes slots and provides no ordered failover.

## During a session

For a five-minute credential fetched at 12:00, Core starts renewal at 12:04:30.
The current allocation can still carry traffic while the request runs.
On success Core rebuilds the allocation on the same route. A failed request
leaves the old allocation available until expiry at 12:05 or earlier path
loss. The worker then tries the next configured route. A healthy backup
stays active until another transition.

Allow for the pool's usual 3–6 seconds between fetches, issuer latency and
connection setup. The refresh context ends by the old expiry. Give the
issuer its own shorter request deadline when needed. Closing the session
cancels the request and waits for callbacks to return.

The application keeps its socket and mux session ID. Packets may be lost
or reordered during reconnection. Remote session state depends on the
paired node's idle limits. Verify a fresh application reply after recovery.

## Embedded adapters

**Xray.** Pass the configuration above to the [Go handler](../xray/README.md#register-a-handler)
that calls `turnrelay.OpenPacket(flow, cfg)`. Each UDP flow has a separate
session. Run `make xray-providers` from this checkout to test a real embedded
Xray flow against two loopback TURN servers with the pinned Xray version.

**sing-box.** In the [Go registry example](../singbox/README.md), call
`singbox.RegisterOutboundWithFetcher(registry, m.Fetch)` with your manager.
Set `"provider": "host"` and use the registered source ID as the outbound
`tag`. Omit `turn_server`, `turn_username` and `turn_password`. Keep the peer
and its identity settings. The existing profile supports one source per
outbound, with UDP or TCP to TURN. TLS and ordered fallback configuration
in the example above are available through the Core Go API.
