# TurnRelay Core v1.2.1 · Local candidate

[Русский](release-notes-v1.2.1.ru.md) · [Go API](api-v1.md) · [Compatibility](compatibility.md)

This patch is unpublished. The [install commands](migration.md#install-the-release)
use Core v1.2.0. Both `xray/v0.3.0` and `singbox/v1.1.0` keep that dependency.
Run [`make release-check`](release-v1.md#prepare-local-manifests) to test
the local Core alone and with each published adapter. The public Go API,
configuration and wire format are unchanged.

## UDP replies on macOS

On Darwin, a new outbound UDP association on an exit server could share
a port with another IPv4 socket. Replies could reach that socket instead.
This affects servers where `exit.ServerOptions.Bind` is empty or set to
a wildcard such as `0.0.0.0` or `::`. Apply the patch on the exit server.

The [server](../exit/server_darwin.go) now asks the OS for a port, closes
the temporary socket and explicitly binds that port before sending data.
It tries up to four candidates total, retrying only if the explicit bind
returns `EADDRINUSE`. Cancellation stops retries. A specific IP or another
OS still uses one bind. The patch adds no datagram retransmissions.

## Local checks

In a macOS loopback test with 256 associations, four replies reached
unrelated sockets before the fix. All 256 reached the intended sockets
afterward. The [regression tests](../exit/server_darwin_test.go) cover
collisions, the attempt limit and cancellation.

The [FinalMask tests](../experiments/xray-finalmask/multiclient_test.go)
now stop reads while keeping writes available during mKCP shutdown and wait
for echo handlers to finish. Only the test harness changed for mKCP.
Xray-core, the transport and the 90-second timeout for the FinalMask test package are unchanged.

These local checks do not establish the cause of the earlier CI timeout.
There are no WAN, CI or 24-hour soak results for this candidate.
