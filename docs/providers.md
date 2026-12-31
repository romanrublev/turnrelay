# Temporary TURN credentials in embedded Go applications

Automatic renewal and named sources require **Core v1.2.0** or later.
The published `xray/v0.2.1` and local `xray/v0.3.0` candidate select this Core version. Existing
`xray/v0.2.0` hosts can upgrade Core directly. The sing-box callback
requires `singbox/v1.1.0` or later.

Use keyed literals for `provider.Credential` and
`turnrelay.TURNEndpoint` when upgrading. Hosts building a mux server
should also use keyed literals for [`mux.ServerOptions`](api-v1.md#single-worker-listeners).

Your Go application obtains credentials from an authorized issuer. The
manager selects the callback by name and Core renews the TURN allocation.
Core includes no VK Calls login or call-link exchange. A stock
Xray or sing-box binary cannot load a Go callback from JSON.

## Obtain credentials over HTTPS

Use `provider/httpturn` for a credential service you control. The optional
package ships with Core and uses the Go standard library. In the example
below the host supplies the endpoint, token and authorized relay addresses.
Use a separate fetcher for each issuer. Pass the resulting callbacks to
[config](#configure-two-sources) below.

```go
package host

import (
    "github.com/romanrublev/turnrelay/provider"
    "github.com/romanrublev/turnrelay/provider/httpturn"
)

func issuer(endpoint, token string, allowed []string) (provider.Fetcher, error) {
    return httpturn.New(httpturn.Options{
        Endpoint:      endpoint,
        BearerToken:   token,
        AllowedRelays: allowed,
    })
}
```

The client sends a GET to the configured HTTPS URL. It sends a bearer
token only when configured and keeps the source ID local. A successful
issuer returns HTTP 200 and a JSON object up to 64 KiB.

```json
{
  "username": "temporary-user",
  "password": "example-only",
  "relays": ["turn.example.org:5349"],
  "ttl": 300
}
```

- Send exactly one lifetime field. Use `expires_at` for an absolute RFC 3339
  timestamp or `ttl` for positive integer seconds counted from request start.
  Return a fresh lease on each request and set `Cache-Control: no-store`.
  Repeating a cached relative TTL would incorrectly extend its lifetime.
- Every relay must be an exact entry in `AllowedRelays`. Use the same
  spelling and port in both places. The host still controls DNS and the
  network destinations those names may resolve to. Configure the TURN
  transport independently. HTTPS protects the request to the issuer.
- Redirects are rejected. The request deadline is the earliest of ten
  seconds, a shorter supplied client timeout and the caller deadline.
  `Options.Client` supplies the transport, including any custom trust roots.
  Supply only a trusted transport. The cookie jar is ignored.
- An HTTP 429 becomes `provider.ErrRateLimited`. Other unsuccessful HTTP
  statuses become `provider.ErrFetch`. Malformed or unauthorized results
  produce `provider.ErrInvalidCredential`. Errors omit bodies and tokens.

## Adapt an existing WebRTC issuer

A trusted application may already receive an ICE server with `username`,
`credential` and an array of `urls`. Have the application verify the issuer,
authorize the endpoints and supply an expiry on every request. This example
adapts an application callback for a TLS route.

```go
package host

import (
    "context"
    "time"

    "github.com/romanrublev/turnrelay"
    "github.com/romanrublev/turnrelay/provider"
    "github.com/romanrublev/turnrelay/provider/ice"
)

func iceTLS(issue func(context.Context, string) (ice.Server, time.Time, error)) provider.Fetcher {
    return func(ctx context.Context, id string) (provider.Credential, error) {
        server, expires, err := issue(ctx, id)
        if err != nil {
            return provider.Credential{}, err
        }
        return server.ForTransport(turnrelay.TransportTLS, expires)
    }
}
```

| Supported URI | Client transport | Default port |
| --- | --- | --- |
| `turn:host` or `turn:host?transport=udp` | UDP | 3478 |
| `turn:host?transport=tcp` | TCP | 3478 |
| `turns:host` or `turns:host?transport=tcp` | TLS over TCP | 5349 |

These are the supported forms of [RFC 7065](https://www.rfc-editor.org/rfc/rfc7065#section-3).
An explicit port overrides the default. Bracket IPv6 literals. The converter
skips STUN, malformed URLs and other transports, removes duplicate addresses
and rejects an empty selection. Core checks `RequiredTransport` before dialing.
See [VK Calls and the v0.7.0-beta migration](vk-calls.md).

## Configure two sources

In your Go 1.27 host module, install Core and the adapter you use.
For a local checkout, follow the [development instructions](migration.md#build-locally).

```sh
go get github.com/romanrublev/turnrelay@v1.2.0
# For embedded Xray-core v26.12.22
go get github.com/romanrublev/turnrelay/xray@v0.2.1
# For embedded sing-box
go get github.com/romanrublev/turnrelay/singbox@v1.1.0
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
  leaves credential caching to the route pools. It preserves invalid-credential
  and rate-limit errors and replaces arbitrary callback errors with
  `provider.ErrFetch`. Never log tokens or passwords in callbacks.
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

Ordinary fetches use a default 3–6 second interval. Scheduled renewal
uses a one-second minimum interval by default. Explicit pool intervals
and rate limits still apply. Allow enough time for the request and setup.
The new expiry must advance beyond the old one when renewing a due
temporary credential. The refresh context ends by the old expiry. Give the
issuer its own shorter request deadline when needed. Closing the session
cancels the request and waits for callbacks to return.

The application keeps its socket and mux session ID. Packets may be lost
or reordered during reconnection. Remote session state depends on the
paired node's idle limits. Verify a fresh application reply after recovery.

## Embedded adapters

**Xray.** Pass the configuration above to the [Go handler](../xray/README.md#register-a-handler)
that calls `turnrelay.OpenPacket(flow, cfg)`. Each UDP flow has a separate
session. Run `make xray-providers` from this checkout to test a real embedded
Xray flow through a local HTTPS issuer and two loopback TURN servers with the pinned Xray version.

For a persistent mKCP stream, run the separate [paired FinalMask example](../examples/xray-dynamic/README.md)
with `make xray-dynamic`. It changes credentials and relays while keeping
the original client and server connections. The [provider tests](../experiments/xray-finalmask/PROVIDERS.md)
exercise single-client and shared-source recovery.

**sing-box.** In the [Go registry example](../singbox/README.md), call
`singbox.RegisterOutboundWithFetcher(registry, m.Fetch)` with your manager.
Set `"provider": "host"` and use the registered source ID as the outbound
`tag`. Omit `turn_server`, `turn_username` and `turn_password`. Keep the peer
and its identity settings. The existing profile supports one source per
outbound, with UDP or TCP to TURN. TLS and ordered fallback configuration
in the example above are available through the Core Go API.
