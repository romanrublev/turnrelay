<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/turnrelay.svg">
  <img src="docs/assets/turnrelay-light.svg" alt="TurnRelay Core — fixed-peer datagrams over TURN in Go" width="100%">
</picture>

[Русский](README.ru.md) · [Xray-core](xray/README.md) · [sing-box](singbox/README.md) · [Go API](docs/api-v1.md) · [Migration](docs/migration.md) · [Measurements](docs/benchmarks.md) · [Protocol](docs/protocol.md)

# TurnRelay Core

Embed a fixed-peer UDP session in a Go application. The host chooses the
peer and owns routing. TurnRelay manages TURN allocations, readiness, queueing,
network changes and shutdown. An independent session has one receiving queue.

**v1.0.1** · Go 1.27 · GPL-3.0 · [Roadmap](ROADMAP.md)

Use an authorized TURN server **and** a compatible remote node. The relay
forwards packets. The remote node understands TurnRelay's session framing.
A plain UDP service cannot serve as that node.

```mermaid
flowchart LR
    A["Xray-core"] --> C["TurnRelay Core"]
    B["sing-box"] --> C
    C <-->|"TURN allocation"| D["TURN server"]
    D <-->|"relayed datagrams"| E["Paired node"]
    E --> F["Host application"]
```

[Release notes](docs/release-notes-v1.md) · [Changelog](CHANGELOG.md) · [Compatibility matrix](docs/compatibility.md)

## Install

In your Go module, add the core library.

```sh
go get github.com/romanrublev/turnrelay@v1.0.1
```

For **sing-box**, add the optional adapter tagged `singbox/v1.0.1`.

```sh
go get github.com/romanrublev/turnrelay/singbox@v1.0.1
```

For **embedded Xray**, add the experimental adapter tagged `xray/v0.1.1`.

```sh
go get github.com/romanrublev/turnrelay/xray@v0.1.1
```

Register the adapter in Go before starting the engine. Both adapters are
external Go modules. Stock JSON alone cannot load them.

## Engine support

| Host | Verified locally on macOS arm64 | How to use it |
| --- | --- | --- |
| [Xray-core v26.11.9](xray/README.md) | Real dispatcher, two-way UDP over local Pion TURN, two isolated flows across a host-signaled restart | Register the experimental Go outbound in an embedded instance |
| [Xray snapshot 900fb489636b](xray/compat/900fb489636b.patch) | Same tests after adapting to the changed Xray API | `make xray-main` applies a patch to a temporary copy of our adapter |
| [sing-box 1.14.10](singbox/README.md) | Outbound registry, lifecycle, fixed-peer UDP and optional exit TCP/UDP | Register the external Go module |
| Mihomo 1.19.35 | Link test with `adapter/outbound` | No runtime adapter yet |

The ongoing 24-hour test covers v1.0.0 only. The v1.0.1 handover fix
needs a separate run. Independent integration review and external
deployments of these versions remain unverified.

See the [Xray design note](docs/xray.md) and [draft for maintainers](docs/xray-discussion.md).

## Test from the repository root

```sh
make xray             # embedded Xray and a loopback TURN server
make check            # core, both adapters, race detector, manifests
make release-check    # fresh Go hosts using a local file proxy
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
and Homebrew packages stay on v0.7.0-beta. Read the [migration guide](docs/migration.md)
before updating a host or reusing a profile.

[Contributing](CONTRIBUTING.md) · [Security](SECURITY.md) · [VPNRouter comparison](docs/vpnrouter-review.md) · [License](LICENSE) · [Attribution](NOTICE)
