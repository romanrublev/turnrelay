# TurnRelay Core v1.0.1 · 21 December 2026

[Русский](release-notes-v1.ru.md) · [Changelog](../CHANGELOG.md) · [Go API](api-v1.md) · [Compatibility](compatibility.md)

TurnRelay Core lets a Go application send UDP datagrams
through an authorized TURN server to one compatible TurnRelay peer. The
application owns routing and limits concurrent flows. The CLI, desktop
client, bundled login and Homebrew packages remain on [v0.7.0-beta](https://github.com/romanrublev/turnrelay/tree/v0.7.0-beta).

In v1.0.0, a worker could miss a `Handover` request during setup or just
after `WaitReady` returned. In v1.0.1 the worker keeps the request and
reconnects on the new path. The public API is unchanged.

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

## Try embedded Xray first

For the [Xray-core outbound](../xray/README.md), give each flow a
fresh packet socket and its own TURN allocation budget. Only the configured
UDP peer is reachable. TCP and arbitrary destinations are unsupported.

Install Go 1.27, a C compiler, Python 3, Git and Make. Run both checks from
the repository root.

```sh
make xray
make release-check
```

The [Xray test](../xray/turnrelay_test.go) uses v26.11.9, a local TURN
server and two flows. The host signals reconnection after a relay restart.
The second command checks imports of all three modules through a
temporary local proxy.

We tested the [sing-box adapter](../singbox/README.md) with 1.14.10.
Its optional TCP/UDP exit requires a session password and a verified
certificate pin.
Mihomo coverage is limited to a build check.

## Check one session against an echo peer

Import
`github.com/romanrublev/turnrelay`, `fmt` and `net`. Give `ctx` a deadline covering
setup and use. Set `cfg.Server` to the peer's IP and port, supply static
TURN credentials or a `provider.Fetcher`, and match the peer's session
password and verified certificate fingerprint.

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

A successful write only queues the packet. Like the [echo test](../api_test.go),
this example verifies a reply. Closing this socket stops its session.

## Upgrading from 0.x and rolling back

The default drops from 30 workers to one. Use `netip.AddrPort` and one active
socket per Dialer. Send 1–1400 bytes to the configured peer, respecting the
path MTU and reserved control prefixes. UDP can lose or reorder packets.
The mixed-version test covers only pinned, authenticated fixed-peer SRTP.

Save both binaries, host source, module files, profiles and certificates
privately. Test a matching pair first. If it fails, stop new sessions, drain
or close flows and restore both ends together. Recheck the pin, exchange
packets and test reconnect before resuming traffic. See the [migration guide](migration.md).

## Evidence and limits

On 21 December 2026, [local measurements](benchmarks.md) on an Apple M4
showed 13,981 allocated bytes per 1200-byte round trip at `6897849` versus
21,613 at v0.7.0-beta. This measures allocations across one process on
loopback. WAN throughput and peak memory in a deployed host remain unverified.

Core v1.0.0 introduced fixes for cancellation, shutdown and UDP reordering
in exit mode. See the [VPNRouter comparison](vpnrouter-review.md).
PavelLizunov's [26 November adoption plan](https://github.com/PavelLizunov/VPNRouter/blob/acc8084165184d013bbde536d0fb2b051b031ce3/plans/phase-standard-turnrelay-adoption-2026-11-26.md)
describes rollback in VPNRouter. Cross-testing with its binaries is pending.
On 14 November hl2mp proposed multiple server passwords and live reload in
[PR #1](https://github.com/romanrublev/turnrelay/pull/1). It closed without merging.

The [API contract](api-v1.md) covers all public core packages. Run
`make api-check` to check declarations and exercise a separate Go host.

The 24-hour test of v1.0.0 was still running at release. A [separate run](release-v1.md)
on v1.0.1 has started. It checks steady echo traffic without calling
`Handover`. Results and independent integration review are pending.
We have no verified external deployment of these versions. The release does
not imply upstream acceptance by either engine project.
