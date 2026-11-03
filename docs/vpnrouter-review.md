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

## Adopted in this change

| Area | Decision and evidence |
|---|---|
| sing-box lifecycle | Implement the two-argument `Start`, use the child scope context and register shutdown there. [The manager](https://github.com/SagerNet/sing-box/blob/v1.14.10/adapter/outbound/manager.go#L79) skips components without this interface. The old adapter failed both registry tests. The new tests also stop the engine and check that new exit associations fail. |
| Connected UDP | The exit advertised UDP but forwarded UDP dials to a TCP-only method. The new adapter binds one association to a numeric peer. A local echo test exercises the same call that previously returned an error. Multi-destination callers still use `ListenPacket`. |
| Client association lifetime | Reject canceled opens, new associations on a closed client and writes after close. Return an error if all 65,536 IDs are occupied. The original implementation spun while holding the table lock. Tests cover a full table and reuse of a free ID. |
| Engine startup race | This fix comes from upstream sing-box. In [1.14.1](https://github.com/SagerNet/sing-box/blob/v1.14.1/route/network.go#L220) startup wrote `started` while a network callback read it. In [1.14.10](https://github.com/SagerNet/sing-box/blob/v1.14.10/route/network.go#L237) startup and [callbacks](https://github.com/SagerNet/sing-box/blob/v1.14.10/route/network.go#L517) use the same lock. Keep the repeated macOS race test. |

These changes preserve the existing wire format and profile defaults.

## Recommended next work

The following findings are from source comparison. The acceptance checks
describe future work and have not been run against the fork here.

| Priority | Downstream change | Local decision and acceptance check |
|---|---|---|
| 1 | KCP reconnects own separate FEC readers in `exit/client.go`, `demux.go` and `fecconn.go` | Port together. Our side close shuts down the shared demux. Close a replaced KCP reader, verify exactly one remains and keep an existing UDP socket exchanging data. |
| 1 | Timer-driven delivery in `exit/reorder.go`, `client.go`, `server.go` and `fecconn.go` | Port on both ends. Our receive loops call `push` but do not schedule `flush`. Test a gap followed by silence, interleaved peers, idle cleanup and a full flow table. Preserve active sequence numbers. |
| 1 | Server session ownership in `mux/server.go`, `exit/listen.go` and `exit/server.go` | Stop handlers on both sides of authentication, release UDP sockets at session end and wait for I/O before returning. Test idle shutdown and simultaneous sessions. Evaluate the fork's 256-association limit with actual workloads before adopting that value. |
| 1 | Certificate verification and stricter options | Keep existing profiles readable. Design an explicit migration for unpinned exit profiles before requiring a fingerprint. Reject invalid IPs and ports early. Test existing WireGuard and exit profiles. |
| 2 | Cancelable allocations and socket cleanup in `relay/relay.go`, `mux/worker.go` and `credpool/pool.go` | Evaluate cancellation during dial, allocation and shutdown separately. The fork uses a different Pion version and assumes static credentials. Exercise timeouts on local relays and test a single relay becoming available again. |
| 2 | Listener cleanup in `obfs/listener.go` and `obfs/srtp.go` | Verify immediate source port reuse and bounded shutdown under pending writes before changing shared listener locking. |
| 2 | Session replacement, deadlines and callback handling in the fork adapter, `pipe.go` and `mux/pool.go` | Benchmark against our existing handover logic. Exercise immediate restart, a quiet connection and an active stream. Avoid two independent restart mechanisms. |
| 2 | UDP payload size checks in `exit/frame.go` | Derive the bound from our actual packet budget. Test the largest accepted payload and the first rejected byte for each address family. |

## Keep separate

Leave subscription formats, capability headers, topology management and
platform-specific restart policies in VPNRouter and vpnctl. The library should
expose stable Go APIs and observable lifecycle behavior. Replacing the whole
adapter would drop existing modes and duplicate our pool management. The
desktop profile still uses VK. Static desktop profiles would need a separate
configuration change and migration tests.
