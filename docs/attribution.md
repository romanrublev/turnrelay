# Source and dependency review for Core v1

Reviewed 2026-12-21. The core and the two external adapters retain the
project's [GPL v3 license](../LICENSE). No new licensing grant is made.
The root [NOTICE](../NOTICE), [sing-box notice](../singbox/NOTICE) and
[Xray notice](../xray/NOTICE) travel with their respective modules.

## Source references

These commits identify the material checked. Except for explicitly pinned
fixtures, the exact upstream checkout used by the original authors is unknown.
The references distinguish an identified port from compatibility targets.

| Local work | Evidence and disposition |
| --- | --- |
| [TURN allocation](../relay/relay.go) | [cacggghp client](https://github.com/cacggghp/vk-turn-proxy/blob/e8a96967dc66f3dbd631596ea6a8b9fe03f9be69/client/main.go#L1-L5) is a flow reference. The repository has a GPL v3 root license. Its client file credits Pion under MIT. The root NOTICE includes the Pion notice and permission text. Login stays in 0.x. |
| [Credential pool](../credpool/pool.go) and [SRTP](../obfs/srtp.go) | Policy follows [credpool.go](https://github.com/anton48/vk-turn-proxy-ios/blob/e1b2566e8ec0ee2c3775b48bdfccbfdb8246d725/pkg/proxy/credpool.go). The independent RFC implementation follows [srtpwrap framing](https://github.com/anton48/vk-turn-proxy-ios/blob/e1b2566e8ec0ee2c3775b48bdfccbfdb8246d725/pkg/proxy/srtpwrap/srtp.go). The [upstream policy](https://github.com/anton48/vk-turn-proxy-ios/blob/e1b2566e8ec0ee2c3775b48bdfccbfdb8246d725/README.md#L37-L39) identifies extra grants by file header. Neither checked file carries an MIT identifier. The previous MIT label was removed. |
| [Group and probe control](../mux/control.go) | The matching server is [anton48/vk-turn-proxy](https://github.com/anton48/vk-turn-proxy/blob/37d6607f5c8f3bc4c84595874c6dafa0f5b1d847/server/group.go#L44-L82). The [probe handler](https://github.com/anton48/vk-turn-proxy/blob/37d6607f5c8f3bc4c84595874c6dafa0f5b1d847/server/main.go#L600-L620) is in the same GPL v3 tree. The integration lab pins this revision as a separate process. |
| [WRAP v1](../obfs/wrapv1.go) | Port from the [Android sources](https://github.com/amurcanov/proxy-turn-vk-android/tree/f4f83bd5d22162ba25dd91ff1d1dc97ca9dd8fda/app/src/main/assets/android-client), including obfs.go and wrap.go. Retain the origin, [GPL v3](https://github.com/amurcanov/proxy-turn-vk-android/blob/f4f83bd5d22162ba25dd91ff1d1dc97ca9dd8fda/LICENSE) and modification date. |
| sing-box, exit, mux, obfs listener | [VPNRouter comparison](vpnrouter-review.md) records the design changes. The [fork license](https://github.com/PavelLizunov/sing-box-vpnctl/blob/bf70c45e8759e328e250ba7eab6d61e4202005d0/LICENSE) includes the sing-box copyright and version 3 or later grant. |
| [Xray adapter](../xray/handler.go) | Go integration with [Xray-core v26.11.9](https://github.com/XTLS/Xray-core/blob/v26.11.9/LICENSE). The compatibility patch applies to this adapter. No Xray code is proposed for inclusion in the core. |

## Build-specific handoff

Run `make notices` with the target Go environment. Keep the ZIP with build
evidence. It contains license and notice texts, including notices on the
directory paths to imported packages. The JSON maps module versions to
components and SHA-256 digests. The four imports cover the core, exit and
both adapters. They exclude tests, the legacy applications, the independent
lab, alternate engine snapshots and code added by an embedding host.

The 2026-12-21 Darwin arm64 check found 40 external module/version pairs.
Linux arm64 and amd64 with CGO disabled each used 46. Nested files include
the Apache license and NOTICE of sing's freelru package and the MIT license
of kcp-go's internal cmsg package. Preserve the full Canonical exception in
juju/ratelimit, both xlib-go license files and all applicable copyright
notices. The scanner follows imported directories. Review individual file
headers, embedded assets, native libraries and custom build tags separately.

Before distributing a specific host binary, repeat the inventory on the
actual host graph, identify any patches and prepare the matching source
and build instructions. Check [GPL v3 sections 4–6](https://opensource.org/license/gpl-3.0)
and the [MPL 2.0 distribution terms](https://www.mozilla.org/en-US/MPL/2.0/)
for covered dependencies including Xray-core and gopher-luar. Verify
source access and preserve notices. The ZIP alone cannot establish
redistribution rights or replace corresponding source. A downstream
engine contribution needs separate approval from the relevant maintainers.
