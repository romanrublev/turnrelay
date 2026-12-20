# Path to v1.0.0

[Русский](ROADMAP.ru.md) · [Compatibility](docs/compatibility.md)

The [October 0.x release](https://github.com/romanrublev/turnrelay/releases/tag/v0.7.0-beta)
bundled applications. [VPNRouter](docs/vpnrouter-review.md) demonstrated a
different use case by integrating a copy of the library. v1 targets hosts
that want to import the transport as a Go dependency.

## Implemented on the development branch

- Fixed-peer Go API, owned sessions, credential callback, cancellable
  readiness, explicit queue and packet limits.
- [Embedded Xray prototype](docs/xray.md), external sing-box outbound,
  independent module tests and a Mihomo link check.
- [Regression coverage](docs/vpnrouter-review.md) for shutdown, reconnects,
  packet budgets and reordering. [Local benchmark](docs/benchmarks.md) and
  an opt-in soak test.

## Gates before stable tags

See the [release draft](docs/release-notes-v1.md) and [verification procedure](docs/release-v1.md).

- [x] Exercise builds and race tests from clean Linux and macOS copies.
      Repeat on the exact candidate before tagging.
- [x] Check mixed 0.7.0-beta and v1 peers in both directions. Document
      [rollback](docs/migration.md#roll-back-to-0x) and rehearse versioned
      imports with independent Go hosts using a local file proxy.
- [x] Exercise controlled loss, delay and handover with Pion and coturn.
      Verify two isolated flows across a host-signaled restart in Xray.
- [ ] Complete the 24-hour soak and review CPU, RSS, heap and goroutines.
      Repeat on independent hosts. Investigate sustained regressions above
      5% in p95 or throughput and quantify losses during full bursts.
- [x] Record the [API contract](docs/api-v1.md), test a separate host,
      measure its peak RSS and [review source attribution](docs/attribution.md).
      Check the pinned CLI and tray archives locally.
- [ ] Validate memory limits and credential renewal with an independent
      integrator. Verify the tap rollout and the final host's distribution terms.
- [ ] Validate published versions from clean consumers before releasing
      each adapter. Keep experimental Xray on its own version line.

Upstream Xray acceptance is a separate milestone. Discuss the proposal
with maintainers before sending code. No upstream submission has been made.
