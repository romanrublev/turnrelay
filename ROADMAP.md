# TurnRelay Core roadmap

[Русский](ROADMAP.ru.md) · [Compatibility](docs/compatibility.md)

The [October 0.x release](https://github.com/romanrublev/turnrelay/releases/tag/v0.7.0-beta)
bundled applications. [VPNRouter](docs/vpnrouter-review.md) demonstrated a
different use case by integrating a copy of the library. v1 targets hosts
that want to import the transport as a Go dependency.

## In v1.0.0

- Fixed-peer Go API, owned sessions, credential callback, cancellable
  readiness, explicit queue and packet limits.
- [Embedded Xray prototype](docs/xray.md), external sing-box outbound,
  independent module tests and a Mihomo link check.
- [Regression coverage](docs/vpnrouter-review.md) for shutdown, reconnects,
  packet budgets and reordering. [Local benchmark](docs/benchmarks.md) and
  an opt-in soak test.

## Validation and follow-up

See the [release notes](docs/release-notes-v1.1.md) and [verification procedure](docs/release-v1.md).
The 24-hour run was still in progress at release. Independent integration
review and external use of v1.0.0 remain unverified.

- [x] Exercise builds and race tests from clean Linux and macOS copies.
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
      integrator. Review distribution terms for the final host.

Homebrew stays on v0.7.0-beta. The [Go modules](docs/migration.md#install-the-release)
use separate tags for the core, sing-box and experimental Xray.

Upstream Xray acceptance is a separate milestone. Discuss the proposal
with maintainers before sending code. No upstream submission has been made.
