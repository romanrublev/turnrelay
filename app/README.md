# turnrelay

The macOS and Linux client runs sing-box in a privileged daemon and uses
the `turnrelay` CLI to manage it. The optional menu bar runs as the login user.
The current source embeds sing-box v1.14.10.

## Choose a build

- On Apple Silicon, [Homebrew](../packaging/homebrew/README.md) installs
  the published binaries. Use `turnrelay` in place of `./bin/turnrelay` below.
- To build this checkout, install Go 1.27 or newer and run the following
  from the `app/` directory.

```
./build.sh
```

This runs `go build -tags "with_wireguard,with_gvisor,with_quic" -o bin/turnrelay .`
and produces `bin/turnrelay`.

## Install

```
sudo ./bin/turnrelay install
```

Installation copies the executable to a root-owned location and records the
invoking user's UID for local control. The daemon starts at boot. To replace an installed
service, disconnect with `down`, run `sudo ./bin/turnrelay uninstall` and
install the new binary. The profile remains in your home directory.

| System | Service | Profile for the login user |
|---|---|---|
| macOS | launchd, `xyz.rublev.turnrelayd` | `~/Library/Application Support/turnrelay/profile.json` |
| Linux | systemd, `turnrelay.service` | `$XDG_CONFIG_HOME/turnrelay/profile.json`, normally `~/.config/turnrelay/profile.json` |

## Configure

Create the profile directory as the login user and restrict the file to mode
`0600`. Use a [configured server](../docs/server-setup.md). Replace all
placeholders and the example IP. The desktop profile currently requires a VK
link. For a static TURN account use the [external adapter](../singbox/README.md)
or the standalone bridge.

```json
{
  "link": "...",
  "server": "203.0.113.5:56004",
  "connections": 18,
  "mode": "srtp",
  "wg_private_key": "...",
  "wg_peer_public_key": "...",
  "wg_address": "10.8.0.2/32"
}
```

Fields:
- `link` - the TURN relay connection link/credential for the provider (VK).
- `links` - an array of links, accepted alongside or instead of `link`.
- `server` - a literal IP and port. Use brackets around IPv6 addresses.
- `log_level` - defaults to `info`. The counters derived from debug logs
  may remain zero at this level.
- `connections` - number of relay connections/workers to use.
- `mode` - transport mode (e.g. `srtp`).
- `wg_private_key` - this client's WireGuard private key.
- `wg_peer_public_key` - the VPS-side WireGuard peer public key.
- `wg_address` - this client's WireGuard tunnel address (CIDR).

Exit mode (no WireGuard, `turnrelay-server` on the VPS) instead sets:
- `server_type` - `"exit"` (default `"wireguard"`).
- `password` - the pre-shared exit-server password.
- `server_fingerprint` - optional but recommended: the exit server's DTLS
  certificate SHA-256 (hex), printed by `turnrelay-server -cert`. When set, the
  client pins it and authenticates the server against an on-path MITM. The
  `wg_*` fields are unused in exit mode.

## Use and verify

```sh
./bin/turnrelay up
./bin/turnrelay status
./bin/turnrelay status --json
./bin/turnrelay down
```

The tray invokes the same CLI on PATH. Start `turnrelay-tray` after installing
the daemon. Set `TURNRELAY_BIN` if the executable is outside PATH.

`connected` indicates that the engine is running. It does not confirm that
traffic reaches the VPS. The daemon invokes `curl` against
`https://api.ipify.org` every 15 seconds to report the observed IPv4 egress.
A blank value means no successful result is available for that poll.

For a first run, record the normal IPv4 egress. After `up`, check that
`status` and an independent request from an application without an explicit
proxy show the expected VPS egress. Stop with `down` if routing fails or
loops. Confirm that normal connectivity returns. This checks only the tested
IPv4 path. CI uses local peers without a privileged TUN or a live provider.
