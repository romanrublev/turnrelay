# turnrelay

[English](README.md) | [Русский](README.ru.md)


TurnRelay is a Go transport for carrying datagrams over WebRTC TURN relays.
Use it as a library, register it in a custom sing-box build or run the
desktop client. You need a server you control and permission to use the relay.

**Beta.** The current source targets sing-box **1.14.10**. The Homebrew
binaries come from the [published release](https://github.com/romanrublev/turnrelay/releases/latest)
and may lag this branch. See the [roadmap](ROADMAP.md).

| Goal | Start here |
|---|---|
| Run the system client on Apple Silicon | [Homebrew and menu bar](packaging/homebrew/README.md) · [profile and checks](app/README.md) |
| Build the macOS or Linux client | [Application guide](app/README.md) |
| Add routing to a Go application | [External sing-box outbound](singbox/README.md) · [working integration](app/internal/engine/engine.go) |
| Set up the server and use a standalone CLI | [Server guide](docs/server-setup.md) and the bridge instructions below |
| Work on the transport | [Protocol](docs/protocol.md) · [Tests](CONTRIBUTING.md) · [VPNRouter comparison](docs/vpnrouter-review.md) |

## Desktop client

On macOS Apple Silicon, install the published client and optional tray with Homebrew.

```sh
brew tap romanrublev/turnrelay
brew install romanrublev/turnrelay/turnrelay
brew install romanrublev/turnrelay/turnrelay-tray  # optional
```

The client uses a privileged service, a local profile and a VPS. Read the
[installation and first-run checks](app/README.md) before starting it.
The desktop profile currently uses VK. The library, outbound and UDP bridge
also support a self-hosted TURN relay with static credentials.

> **Service and account risk.** A call provider may restrict this use and
> suspend accounts. Check the provider's rules first. For exit mode, verify
> the server certificate fingerprint. See [SECURITY.md](SECURITY.md).

## How it works

```
your traffic ─▶ sing-box (routing rules)
                   └─ wireguard endpoint ──detour──▶ turnrelay
                                                        │  N TURN allocations,
                                                        │  each obfuscated as media
                                                        ▼
                              TURN relay (whitelisted) ──▶ your VPS ──▶ internet
```

- **turnrelay** spreads datagrams across parallel TURN allocations. Network
  conditions affect throughput, loss and arrival order.
- **WireGuard** authenticates peers and encrypts the inner IP packets.
- **sing-box** applies routing rules and selects the outbound.

That is the WireGuard deployment. You can also skip the `turnrelay-udp` bridge
and register the native `turnrelay` outbound directly in sing-box (the
[`singbox/`](singbox/) module), and skip WireGuard entirely with the
`turnrelay-server` exit mode (`"server_type": "exit"`), where the server dials
destinations itself. See [singbox/README.md](singbox/README.md) and
[docs/server-setup.md](docs/server-setup.md#exit-server-no-wireguard).

Two deployments, same building blocks:

- **Exit abroad:** the VPS is outside the restricted network; turnrelay is the
  exit.
- **Detour:** the VPS is inside the restricted network and forwards into
  another tunnel (VLESS, Hysteria2, ...) that leaves it, so the foreign tunnel
  rides over turnrelay.

## Install the standalone UDP bridge

Requires Go 1.27+.

```bash
go install github.com/romanrublev/turnrelay/cmd/turnrelay-udp@latest
```

or from a clone:

```bash
git clone https://github.com/romanrublev/turnrelay
cd turnrelay
make build        # produces bin/turnrelay-udp
```

## Run the UDP bridge with WireGuard

You need a VPS (the exit) and, for the VK provider, a VK call link.

**1. Set up the server.** On a fresh Debian/Ubuntu VPS, as root:

```bash
scp scripts/vps-setup.sh root@<vps-ip>:/root/
ssh root@<vps-ip> './vps-setup.sh <vps-ip>'
```

This installs WireGuard and the relay-side server, prints the WireGuard keys
and the address to point the client at. Full walk-through, including the
client WireGuard config: [docs/server-setup.md](docs/server-setup.md).

**2. Run the client bridge.** On your machine:

```bash
turnrelay-udp \
  -provider vk \
  -link https://vk.ru/call/join/<hash> \
  -server <vps-ip>:56004 \
  -n 18
```

Wait for `worker 0 up`. It listens on `127.0.0.1:9000` and presents the pipe
as a plain UDP socket that a WireGuard client points its `Endpoint` at.

**3. Route with sing-box.** Give sing-box a `wireguard` endpoint whose peer is
`127.0.0.1:9000` and let its rules do the routing. A minimal config and the
key material are in [docs/server-setup.md](docs/server-setup.md).

**No WireGuard?** Run `turnrelay-server` on the VPS instead of the relay-side
server: it terminates the transport and dials destinations itself, password
authenticated. sing-box then sets `"server_type": "exit"` on the `turnrelay`
outbound and needs no `wireguard` endpoint; without sing-box, `turnrelay-proxy`
is a local SOCKS5 front for any other client. See
[docs/server-setup.md](docs/server-setup.md#exit-server-no-wireguard).

## Configuration

`turnrelay-udp` flags:

| flag | meaning |
|---|---|
| `-provider` | `vk` (VK call link) or `static` (fixed relay credentials) |
| `-link` | VK call link; repeat for more (provider `vk`) |
| `-turn`, `-turn-user`, `-turn-pass` | relay `host:port` and credentials (provider `static`) |
| `-server` | your VPS `host:port` running the relay-side server |
| `-n` | number of TURN allocations (default 30, about 18 per credential) |
| `-mode` | obfuscation: `srtp` (default), `wrap`, `dtls` |
| `-tcp` | reach the relay over TCP instead of UDP (slower, more robust) |
| `-listen` | local UDP socket (default `127.0.0.1:9000`) |
| `-stats` | stats log interval |

Notes:

- **UDP to the relay is the default and the big performance lever.** TCP causes
  TCP-over-TCP meltdown; only fall back to it if UDP is blocked.
- **Connections are cumulative bandwidth but also the ban vector.** Each
  allocation appears as a participant in the call. Keep `-n` modest; the max
  is 60.
- **VK captcha is solved automatically** and credentials are cached; you do not
  normally need to touch a browser.

## Documentation

- [singbox/README.md](singbox/README.md) - the native sing-box `turnrelay` outbound and exit mode.
- [docs/protocol.md](docs/protocol.md) - the wire protocol, hop by hop.
- [docs/server-setup.md](docs/server-setup.md) - server and client setup.
- [ROADMAP.md](ROADMAP.md) - what is done and what is planned.

## Credits

Built on the work of the VK-TURN community, reusing ideas and, where noted in
file headers, code from:

- [cacggghp/vk-turn-proxy](https://github.com/cacggghp/vk-turn-proxy) (GPL-3.0)
- [anton48/vk-turn-proxy-ios](https://github.com/anton48/vk-turn-proxy-ios) (GPL-3.0)
- [amurcanov/proxy-turn-vk-android](https://github.com/amurcanov/proxy-turn-vk-android) (GPL-3.0)

See [NOTICE](NOTICE) for details.

## License

GPL-3.0. See [LICENSE](LICENSE).
