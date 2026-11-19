# TurnRelay in VPNRouter

Comparison on 2026-12-21. The reference is TurnRelay
[`4c3dc7ad`](https://github.com/romanrublev/turnrelay/tree/4c3dc7ad19f564bf6a1e82ab53038cb85a835420).
I compared the 15 paths in the fork's
[manifest](https://github.com/PavelLizunov/sing-box-vpnctl/blob/bf70c45e8759e328e250ba7eab6d61e4202005d0/protocol/turnrelay/UPSTREAM)
with this revision after normalizing import paths. The static provider file
matches after normalization. I also reviewed the separate adapter, pipe,
options and regression tests in the [fork tree](https://github.com/PavelLizunov/sing-box-vpnctl/tree/bf70c45e8759e328e250ba7eab6d61e4202005d0/protocol/turnrelay).

## Where the changes live

- [VPNRouter](https://github.com/PavelLizunov/VPNRouter/blob/acc8084165184d013bbde536d0fb2b051b031ce3/VPNRouter.Core/Services/TurnRelayUriParser.cs)
  imports profiles, checks engine capabilities and validates the exit
  fingerprint. Its [model](https://github.com/PavelLizunov/VPNRouter/blob/acc8084165184d013bbde536d0fb2b051b031ce3/VPNRouter.Core/Models/TurnRelayConfig.cs)
  defaults to static TURN and exit mode. The [client integration notes](https://github.com/PavelLizunov/VPNRouter/blob/acc8084165184d013bbde536d0fb2b051b031ce3/plans/phase-standard-turnrelay-adoption-2026-11-26.md)
  describe restart and rollback of profiles on multiple platforms.
- [sing-box-vpnctl](https://github.com/PavelLizunov/sing-box-vpnctl/releases/tag/v1.14.4-vpnctl.4)
  embeds a subset of the Go packages. Its adapter supports static TURN,
  exit mode and pinned SRTP/DTLS sessions. It replaces the adapter and the
  packet pipe. Our bridge, WireGuard mode, VK provider and desktop app
  are outside that subset.
- [vpnctl](https://github.com/PavelLizunov/vpnctl/blob/b4150d4cfd99ff91916c64e88fff6a075758ae50/docs/specs/turnrelay.md)
  manages relay and exit provisioning. Its [server build](https://github.com/PavelLizunov/vpnctl/blob/b4150d4cfd99ff91916c64e88fff6a075758ae50/tools/turnrelay-server/build.sh)
  checks out our revision and overlays the fork's patches. Its field
  results apply to that paired build. We did not test cross-version
  interoperability with those binaries.

## First stage on 0.x

| Area | Decision and evidence |
|---|---|
| sing-box lifecycle | Implement the two-argument `Start`, use the child scope context and register shutdown there. [The manager](https://github.com/SagerNet/sing-box/blob/v1.14.10/adapter/outbound/manager.go#L79) skips components without this interface. The old adapter failed both registry tests. The new tests also stop the engine and check that new exit associations fail. |
| Connected UDP | The exit advertised UDP but forwarded UDP dials to a TCP-only method. The new adapter binds one association to a numeric peer. A local echo test exercises the same call that previously returned an error. Multi-destination callers still use `ListenPacket`. |
| Client association lifetime | Reject canceled opens, new associations on a closed client and writes after close. Return an error if all 65,536 IDs are occupied. The original implementation spun while holding the table lock. Tests cover a full table and reuse of a free ID. |
| Engine startup race | This fix comes from upstream sing-box. In [1.14.1](https://github.com/SagerNet/sing-box/blob/v1.14.1/route/network.go#L220) startup wrote `started` while a network callback read it. In [1.14.10](https://github.com/SagerNet/sing-box/blob/v1.14.10/route/network.go#L237) startup and [callbacks](https://github.com/SagerNet/sing-box/blob/v1.14.10/route/network.go#L517) use the same lock. Keep the repeated macOS race test. |

These changes preserve the existing wire format and profile defaults.

## Core v1 follow-up

Local regression tests exercise the following changes. The implementation
preserves the existing frame layout. It has not been tested against a
separately built VPNRouter binary.

| Area | Evidence |
| --- | --- |
| KCP replacement | [Client tests](../exit/client_test.go) force replacement, check the old FEC reader exits and continue UDP traffic. |
| UDP reorder | [Gap tests](../exit/udp_gap_test.go) deliver after silence at both endpoints. [Capacity tests](../exit/reorder_test.go) cover sequence continuity. |
| Session shutdown | [Mux tests](../mux/server_test.go) cover pre-authentication and active I/O. [Exit tests](../exit/shutdown_test.go) check session expiry, sockets, resolver cancellation and listener shutdown. |
| Identity | [Profile tests](../singbox/options_test.go) require a pin for exit. [Handshake tests](../obfs/pinning_test.go) check matching and mismatched certificates. |
| Cancellation | [Relay](../relay/relay_test.go) covers canceled setup and a silent server. [Pool](../credpool/pool_test.go) covers a blocked credential refresh. |
| Source lifetime | [Entry tests](../obfs/persource_test.go) verify late cleanup cannot delete a replacement. |
| Deadline and network changes | [Dialer](../dialer_test.go) covers blocked reads and writes, deadline changes and 100 start/stop cycles. The existing handover path stays in place. |
| Payload budget | [Unit tests](../exit/frame_test.go) cover IPv4, IPv6 and domain boundaries. [Full-stack tests](../exit/integration_test.go) exercise IPv4 over the local relay. |

No fixed limit of 256 associations was imported. Host-level resource budgets,
independent field trials and testing with upstream releases remain open.
The 0.x application and provider login are outside the v1 library.
