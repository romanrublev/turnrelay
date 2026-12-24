# Contributing to TurnRelay Core

[Русский](CONTRIBUTING.ru.md) · [Roadmap](ROADMAP.md)

Use Go 1.27 with a working C toolchain for the race detector. Run commands
from the repository root. Tests open loopback sockets. Do not put live
credentials or third-party endpoints in tests, fixtures or logs.

| Command | Scope |
| --- | --- |
| `make check` | Vet, race tests, core build, dependency boundary and manifest checks in all three modules |
| `make api-check` | Compare [public declarations](docs/api-v1.md) and run a separate host under the race detector. Review all changes before updating the snapshot with `go run ./test/compat/testdata/api`. |
| `make xray` | Embedded Xray v26.12.22 and local peer |
| `make xray-main` | Same adapter on the earlier Xray snapshot `900fb489636b` |
| `make check-xray-examples` | Verify matching Xray versions, vet and race-test the paired example and FinalMask lab |
| `make xray-tip` | Resolve upstream main once and test the adapter and FinalMask lab on that revision |
| `make singbox check-latest` | Pinned and latest stable sing-box |
| `make consumers` | Python 3, Git and Go. Tests checked-in package contents via an isolated file proxy. Stage new files before running. |
| `make candidate` | Simulate versioned imports without local replacements in the temporary manifests. |
| `make release-check` | Check the [target versions](release/versions.json) in three temporary hosts, including the core alone. |
| `make notices` | Collect [production notices](docs/attribution.md) and SHA-256 digests for the target in `dist/notices/`. |
| `make release-stage` | Repeat target imports and [save local manifests](docs/release-v1.md#prepare-local-manifests) from a clean checkout. |
| `make mixed` | Both directions between 0.7.0-beta and v1. Requires the 0.7.0-beta commit in local Git history. |
| `make impairment` | Controlled drops, delay and handover on local Pion and coturn. Requires Docker. |
| `make mihomo` | Build and link the Mihomo outbound package in a temporary module |
| `make integration` | [Docker lab](test/integration/README.md), needs Linux TUN and container NET_ADMIN |
| `make bench` / `make soak SOAK=2m` | Benchmarks and an optional [loopback run](docs/benchmarks.md) |
| `TURNRELAY_BURST=1 go test -race -count=1 -run '^TestPoolEchoBurst$' ./mux` | Send 200 datagrams at once. This can overflow the host's UDP receive buffers. The regular four-worker test verifies all 200 payloads with up to 16 outstanding. |

Keep the core free of engine and device dependencies. Use a separate Go
module for an engine. Prove real exchange, destination rejection and teardown
before claiming support. Include a regression test for behavior changes.
Keep module requirements and sums tidy and run `actionlint` for CI changes.
Document wire changes and test both sides. Retain attribution in [NOTICE](NOTICE).
