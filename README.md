<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/turnrelay.svg">
  <img src="docs/assets/turnrelay-light.svg" alt="TurnRelay Core — fixed-peer datagrams over TURN in Go" width="100%">
</picture>

[Русский](README.ru.md) · [Xray-core](xray/README.md) · [sing-box](singbox/README.md) · [Go API](docs/api-v1.md) · [Migration](docs/migration.md) · [Measurements](docs/benchmarks.md) · [Protocol](docs/protocol.md)

# TurnRelay Core

TurnRelay is an **embeddable Go library for fixed-peer UDP over TURN**.
Each session connects to one compatible TurnRelay peer. Your application
signals network handover with `Dialer.Handover` and keeps the same
`net.PacketConn` while TurnRelay reconnects. Packets can be lost or
reordered during the switch.

**[TurnRelay Core v1.2.1](https://github.com/romanrublev/turnrelay/releases/tag/v1.2.1)** · Go 1.27 · GPL-3.0 · [Roadmap](ROADMAP.md)

[Core v1.2.1](docs/release-notes-v1.2.1.md) fixes a UDP port collision on
macOS exit servers. Upgrade Core in the exit server's Go module. Both
adapters still declare Core v1.2.0 as their minimum version.

For Xray-core v26.12.31, use [xray/v0.3.0](xray/README.md).
The published [xray/v0.2.1](https://github.com/romanrublev/turnrelay/tree/xray/v0.2.1/xray)
targets v26.12.22. Register either Xray adapter or [singbox/v1.1.0](singbox/README.md) in Go.
Stock Xray-core and sing-box binaries cannot load these adapters from JSON.

## Quick start on loopback

From the repository root with Go 1.27, run the [paired example](examples/xray-paired/README.md).
It starts its own Pion TURN server and peer. Go may need to download modules.
No external TURN account or configuration is required.

```sh
make xray-paired
```

Or run `(cd examples/xray-paired && go run .)`. The example embeds Xray-core
v26.12.31, opens two independent UDP flows and checks replies on each before
and after a relay restart. The host explicitly calls `Handover` for both
flows. Look for two distinct sessions before the restart, the same sessions
after handover and zero active workers on shutdown. This exercise doesn't
test automatic outage detection.

The [UDP FinalMask experiment](experiments/xray-finalmask/README.md)
connects multiple clients to one mKCP listener and tests automatic
recovery after a loopback TURN restart. It pins Xray v26.12.31
and requires a C compiler for race detection.

```sh
make xray-finalmask
```

**With Core v1.1.0** you can select UDP, TCP or verified TLS over TCP
for the client-to-TURN connection and configure [ordered fallback servers](docs/api-v1.md#turn-transport-and-failover).
The relay still sends UDP to the peer. Run [`make xray-transports`](experiments/xray-finalmask/TRANSPORTS.md)
to test all three with mKCP.

**New in Core v1.2.0.** [Fetch temporary TURN credentials over HTTPS](docs/providers.md#obtain-credentials-over-https)
or use [an existing WebRTC issuer](docs/providers.md#adapt-an-existing-webrtc-issuer).
Run `make xray-providers` to test an Xray UDP flow through a local HTTPS
issuer and two TURN servers before and after renewal.

Run [`make xray-dynamic`](examples/xray-dynamic/README.md) to keep one mKCP
stream open across three TURN accounts. The [provider tests](experiments/xray-finalmask/PROVIDERS.md)
cover automatic renewal and failover over UDP, TCP and verified TLS.
See the [UDP rotation results](experiments/xray-finalmask/ROTATION.md)
and [v1.2.0 release notes](docs/release-notes-v1.2.md).

[Two-node tests with delay and loss](experiments/xray-finalmask/NODES.md) compare end-to-end recovery and socket timeouts.

[Compare the paths](experiments/xray-finalmask/RESULTS.md) with direct
mKCP and the standard TURN proposal. FinalMask and automatic recovery
are experimental and separate from the released Xray adapter.

## Install in a Go application

Install the published Core and, if you embed an engine, its adapter.

```sh
go get github.com/romanrublev/turnrelay@v1.2.1

# Embedded Xray-core v26.12.31
go get github.com/romanrublev/turnrelay/xray@v0.3.0

# Embedded sing-box
go get github.com/romanrublev/turnrelay/singbox@v1.1.0
```

Register the [Xray handler](xray/README.md#register-a-handler) through
`v.Outbound.AddHandler`. If your host still embeds Xray-core v26.11.9,
keep [`xray/v0.1.2`](https://github.com/romanrublev/turnrelay/tree/xray/v0.1.2/xray).

## How it works

Use an authorized TURN server **and** a compatible remote node. The relay
forwards packets. The remote node understands TurnRelay's session framing.
A plain UDP service cannot serve as that node. The host owns routing and
gives each independent flow its own session and receive queue.

```mermaid
flowchart LR
    A["Xray-core"] --> C["TurnRelay Core"]
    B["sing-box"] --> C
    C <-->|"TURN allocation"| D["TURN server"]
    D <-->|"relayed datagrams"| E["Paired node"]
    E --> F["Host application"]
```

[Release notes](docs/release-notes-v1.2.md) · [Changelog](CHANGELOG.md) · [Compatibility matrix](docs/compatibility.md)

## Engine support

| Host | Verified locally on macOS arm64 | How to use it |
| --- | --- | --- |
| [Xray-core v26.12.31](xray/README.md) | Real dispatcher, two-way UDP over local Pion TURN, two isolated flows across a host-signaled restart | Register `xray/v0.3.0` in Go |
| [Xray snapshot dac0d69edc43](test/compat/check.sh) | Same tests with the local core on an earlier commit | `make xray-main` uses the same adapter source |
| [sing-box 1.14.10](singbox/README.md) | Outbound registry, lifecycle, fixed-peer UDP and optional exit TCP/UDP | Register the external Go module |
| Mihomo 1.19.35 | Link test with `adapter/outbound` | No runtime adapter yet |

No 24-hour soak or WAN comparison of the three TURN transports has been
completed on Core v1.2.1.

The separate [FinalMask + mKCP experiment](experiments/xray-finalmask/README.md)
preserved one stream across a [WAN relay restart](experiments/xray-finalmask/WAN.md)
on a VPN route. The result covers one trial with a cooperating exit.

See the [Xray design note](docs/xray.md) and [Xray discussion #7718](https://github.com/XTLS/Xray-core/discussions/7718).

## Test from the repository root

```sh
make xray                 # embedded Xray and a loopback TURN server
make check                # core, both adapters, race detector, manifests
make check-xray-examples  # paired example and FinalMask lab
make xray-transports      # mKCP across UDP, TCP and TLS relay restarts
make release-check        # local Core with the published adapters in fresh hosts
```

[The paired-node test](xray/turnrelay_test.go) starts both ends and verifies
the replies. [The integration lab](test/integration/README.md) exercises
coturn, an independent peer and WireGuard in Docker.

## Open a session

Import `github.com/romanrublev/turnrelay`, `fmt` and `net`. Give `ctx` a deadline
covering setup and the echo exchange. Set `cfg.Server` to the IP and port of
a paired mux peer that echoes packets. Supply your authorized TURN endpoint
and credentials, the peer's session password and its verified certificate pin.
Keep secrets in the host.

```go
pc, err := turnrelay.OpenPacket(ctx, cfg)
if err != nil {
	return err
}
defer pc.Close()
_, err = pc.WriteTo([]byte("ping"), net.UDPAddrFromAddrPort(cfg.Server))
if err != nil {
	return err
}
buf := make([]byte, turnrelay.MaxPayload)
n, _, err := pc.ReadFrom(buf)
if err != nil {
	return err
}
if string(buf[:n]) != "ping" {
	return fmt.Errorf("unexpected echo")
}
return nil
```

Start with one worker per independent flow. The transport accepts 1–1400 bytes
before wrapping, subject to the path MTU and [reserved prefixes](docs/migration.md).
UDP can lose or reorder packets. A successful write means the packet was queued.
Use `New`, `Start`, `WaitReady`, `Stats` and `Handover` for explicit control.

## Upgrading from 0.x

[Client and CLI sources](https://github.com/romanrublev/turnrelay/tree/v0.7.0-beta)
and Homebrew packages stay on v0.7.0-beta. v1 ships as Go modules.
Read the [migration guide](docs/migration.md) before updating a host or
reusing a profile.

[Contributing](CONTRIBUTING.md) · [Security](SECURITY.md) · [VPNRouter comparison](docs/vpnrouter-review.md) · [License](LICENSE) · [Attribution](NOTICE)
