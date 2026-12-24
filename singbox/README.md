# TurnRelay outbound for sing-box

This external Go module targets sing-box 1.14.10. Install the separately
tagged adapter (`singbox/v1.1.0`) in your Go 1.27 host module.

```sh
go get github.com/romanrublev/turnrelay/singbox@v1.1.0
```

Register it in Go before parsing profiles. A stock binary cannot load the
adapter from JSON alone. For local development, see the [checkout instructions](../docs/migration.md#build-locally).

```go
registry := outbound.NewRegistry()
singbox.RegisterOutbound(registry)
```

Here `outbound` is `github.com/sagernet/sing-box/adapter/outbound` and
`singbox` is `github.com/romanrublev/turnrelay/singbox`. See the
[registry tests](outbound_test.go) for startup, shutdown and actual traffic.

**Since singbox/v1.1.0.** Use [host-supplied credentials](../docs/providers.md#embedded-adapters)
with `RegisterOutboundWithFetcher` and a matching outbound tag. The default
registration continues to require static credentials.

## Fixed-peer example

```json
{
  "type": "turnrelay",
  "tag": "paired",
  "provider": "static",
  "turn_server": "turn.example.org:3478",
  "turn_username": "<provided by host>",
  "turn_password": "<provided by host>",
  "server": "192.0.2.10",
  "server_port": 56004,
  "connections": 1,
  "mode": "srtp"
}
```

Use a literal peer IP. The default `server_type` is `wireguard` for
compatibility with the paired WireGuard peer. Only its UDP address is valid.
Use a peer identity check in the inner protocol or supply a verified DTLS pin.
`udp` selects transport to TURN, with UDP as default and TCP when false.
`detour` and `bind_interface` apply to sockets to the TURN relay.

## Optional exit

Set `server_type` to `exit` and provide both `password` and
`server_fingerprint` for a server running the [exit library](../exit/listen.go).
The fingerprint is the 64-character hexadecimal SHA-256 of the certificate
returned by `obfs.CertFingerprint`. Verify it over a trusted channel. Keep
the certificate stable between starts. The session password and TURN
password have different purposes. Connected UDP requires a numeric address
and nonzero port. Multi-destination callers use `ListenPacket`.

The old call-link provider and its login options remain on 0.x. Read the
[migration guide](../docs/migration.md) before upgrading. Run `make singbox`
or `make check-latest` at the repository root.
