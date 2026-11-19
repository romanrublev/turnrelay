# Path to v1.0.0

[Русский](ROADMAP.ru.md) · [Compatibility](README.md#engine-support)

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

- [ ] Repeat builds and race tests on Linux and macOS from a clean checkout.
- [ ] Complete a 24-hour soak with no sustained resource growth. Profile CPU,
      RSS and recovery on independent TURN hosts under loss and jitter.
      Investigate any reproducible throughput or p95 regression above 5%.
- [ ] Verify mixed-version behavior and budget limits with an independent
      integrator. Review callbacks, memory bounds and the public API.
- [ ] Review module versions, licenses, provenance and release notes.
      Validate the candidate root module first and re-test consumers with
      published version requirements before tagging each adapter.
- [ ] Document a rollback to 0.x. Release the core as `v1.0.0` only after
      these checks. Use separate module tags such as `singbox/v1.0.0`.
      Xray may remain experimental with its own `xray/v0.x.y` tags.

Upstream Xray acceptance is a separate milestone. Discuss the proposal
with maintainers before sending code. No upstream submission has been made.
