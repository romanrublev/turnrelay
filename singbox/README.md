# turnrelay sing-box outbound

This Go module registers a native `turnrelay` outbound in
[sing-box](https://github.com/SagerNet/sing-box), so a routing client
configures the transport in one JSON block, with no separate `turnrelay-udp`
process. It is a separate module: the core `github.com/romanrublev/turnrelay`
library stays free of the sing-box dependency tree.

## Config

The fragments below assume your application defines the named rule sets.
Use a literal IP for the VPS. For a self-hosted relay, select
`"provider": "static"` and supply `turn_server`, `turn_username` and `turn_password`
instead of a call link. Keep credentials out of version control.

```json
{
  "outbounds": [
    { "type": "turnrelay", "tag": "relay",
      "provider": "vk", "call_link": "https://vk.ru/call/join/<hash>",
      "server": "203.0.113.5", "server_port": 56004,
      "connections": 30, "mode": "srtp" },
    { "type": "direct", "tag": "direct" }
  ],
  "endpoints": [
    { "type": "wireguard", "tag": "wg", "detour": "relay",
      "address": ["10.8.0.2/32"], "private_key": "<client wg key>",
      "peers": [{ "address": "203.0.113.5", "port": 56004,
                  "public_key": "<server wg key>",
                  "allowed_ips": ["0.0.0.0/0", "::/0"] }] }
  ],
  "route": { "rules": [
      { "rule_set": "geosite-ru", "outbound": "direct" },
      { "rule_set": "geoip-ru",   "outbound": "direct" } ],
    "final": "wg" }
}
```

Options: `provider` (`vk` default, or `static`), `call_link` / `call_links`,
`turn_server` / `turn_username` / `turn_password` (`static`),
`server` / `server_port` (the VPS running the relay-side server, an IP),
`connections` (default 30, max 60), `mode` (`srtp` default, `wrap`, `dtls`),
`password` (`wrap`, and required for `server_type: "exit"`), `server_type`
(`wireguard` default, or `exit`), `server_fingerprint` (exit mode: the exit
server's DTLS certificate SHA-256 as hex, which pins and authenticates the
server against an on-path MITM; see below), `captcha` (`auto` default, `fail`,
`wait`), `udp` (default true). `detour` and `bind_interface` on the outbound
apply to the sockets towards the VK API and the relay.

## Exit mode (no WireGuard)

With a `turnrelay-server` on the VPS (see the [server guide](../docs/server-setup.md)), set
`server_type` to `exit`: the outbound becomes a normal TCP+UDP proxy outbound
and no `wireguard` endpoint is needed.

```json
{
  "outbounds": [
    { "type": "turnrelay", "tag": "relay",
      "server_type": "exit", "password": "<pre-shared password>",
      "server_fingerprint": "<verified 64-character hex fingerprint>",
      "provider": "vk", "call_link": "https://vk.ru/call/join/<hash>",
      "server": "203.0.113.5", "server_port": 56004,
      "connections": 30, "mode": "srtp" },
    { "type": "direct", "tag": "direct" }
  ],
  "route": { "rules": [
      { "rule_set": "geosite-ru", "outbound": "direct" },
      { "rule_set": "geoip-ru",   "outbound": "direct" } ],
    "final": "relay" }
}
```

`server_type` defaults to `wireguard` (the detour setup above). In `exit`
mode `password` is required. TCP uses `DialContext`. For UDP, use
`ListenPacket` for multiple destinations or `DialContext` with a numeric
peer IP and a nonzero port for a connected socket. Connected reads accept
only replies from that peer.

### Authenticating the exit server (recommended)

Exit-mode DTLS is unauthenticated by default, so an on-path party (the TURN
relay itself, or a network attacker) could terminate DTLS, read all proxied
traffic, and capture the session token. To prevent this, pin the server's
certificate:

1. Run the server with a persisted certificate: `turnrelay-server -cert
   /etc/turnrelay/cert.pem ...`. It prints its certificate fingerprint at
   startup (`DTLS certificate fingerprint: <hex>`).
2. Put that hex in the outbound as `"server_fingerprint": "<hex>"`.

The client then verifies the server's certificate and refuses any other. This
is how WebRTC authenticates DTLS, so the call-media disguise is unaffected.
Without `server_fingerprint` the legacy unauthenticated behaviour is kept.

## Integrating the outbound

This module targets **sing-box v1.14.10**. A stock sing-box binary does not
register `turnrelay`. See [the application engine](../app/internal/engine/engine.go)
for a complete example and [the loopback test](../app/internal/engine/engine_test.go)
for a configuration that requires no privileged interface.

1. Pass the result of `include.OutboundRegistry()` to
   `turnrelaybox.RegisterOutbound` and use that same registry in `box.Context`.
2. Decode the configuration with that context before calling `box.New`.
3. Start the box and call `Close` on shutdown. The manager passes a child
   `*adapter.Scope` to the outbound and closes its workers, subscription and
   exit client with that scope.

The old single-argument `Start` contract in v1.14.0 and v1.14.1 is incompatible
with this adapter. In v1.14.4 and v1.14.10 the manager skips outbounds that
do not implement `adapter.Lifecycle`, even when configuration decoding succeeds.
The module checks the interface at compile time. Run `make singbox` from the
repository root to test the pinned version and `make check-latest` to run the
adapter tests as an external consumer with the latest stable sing-box.
