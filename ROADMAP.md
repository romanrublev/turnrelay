# Roadmap

[English](ROADMAP.md) | [Русский](ROADMAP.ru.md)


`turnrelay` is in beta. This is where it is and where it is going. Order and
scope may change.

## Done

**Core transport (library + CLI).**

- `turnrelay` Go library: N TURN allocations presented as one UDP dialer
  (`DialContext`/`ListenPacket`), usable as a sing-box `N.Dialer`.
- Obfuscation modes: `srtp` (DTLS-SRTP, the default), `wrap` (WDTT-style RTP
  envelope), `dtls` (legacy).
- Credential providers: `vk` (anonymous join of a VK call link, with the
  captcha solved automatically) and `static` (fixed credentials for any relay,
  e.g. self-hosted coturn).
- Quota-aware credential pool: about 18 allocations per credential, automatic
  re-fetch, cooldowns and a shared uplink queue.
- `turnrelay-udp` CLI: a local UDP bridge that a WireGuard client points at,
  so the transport works with sing-box (or any WireGuard client) today.
- Server side: works with the unmodified upstream relay-side server; a docker
  interop test and a VPS setup script are included.
- Native sing-box outbound: a `turnrelay` outbound type, shipped as the
  `github.com/romanrublev/turnrelay/singbox` module, so the config is a single
  block and no separate `turnrelay-udp` process is needed. GUI clients and
  custom sing-box builds register it. See `singbox/README.md`.
- Proxy-exit server mode: `turnrelay-server` terminates the transport and
  dials destinations itself (session-authenticated with a pre-shared
  password, KCP+smux for TCP, framed datagrams for UDP), so WireGuard is
  optional. The sing-box outbound gains `server_type: "exit"` (a normal
  TCP+UDP outbound) and `turnrelay-proxy` is a local SOCKS5 front for any
  other client.
- System client for macOS and Linux, a separate tray and Apple Silicon Homebrew builds.
- sing-box 1.14.10 lifecycle support, connected exit UDP sockets and an
  external consumer check.
- Adaptive block recovery and per-flow UDP reordering.

## Next

Prioritize session shutdown, delivery after quiet intervals and compatibility
testing across upgrades. The [VPNRouter review](docs/vpnrouter-review.md)
lists candidate changes and acceptance checks. Upstream inclusion remains an
[open proposal](https://github.com/SagerNet/sing-box/issues/4534).

## Later

- **More obfuscation interop.** Verified interop for `wrap` against the WDTT
  and FreeTurn server families; a CSQTT (RTP/VKQUIC) mode.
- **More credential carriers.** The transport is not VK-specific. Other
  WebRTC call services with whitelisted relays can be added as providers.
- **Xray transport.** The same dialer for Xray-core, if maintainers are
  receptive.

## Non-goals

- No plaintext / no-obfuscation mode - it gets accounts banned.
- No captcha-solving service or account farming.
