# TurnRelay Core wire protocol

[Overview](../README.md) · [Migration](migration.md) · [Security](../SECURITY.md)

## 1. Overview

The host opens one session to a fixed remote peer. A worker establishes one
TURN allocation and a wrapped channel to the peer. The default is one worker
and the maximum is 60. A session owns uplink, retry and downlink queues.
Each write enqueues a datagram of 1–1400 bytes. Control prefixes are reserved.
Datagram order and reliable delivery are the application's responsibility.

| Hop | Responsibility |
| --- | --- |
| Host → adapter | Select the fixed peer and own cancellation |
| Adapter → Dialer | Open a session, wait for the worker and exchange datagrams |
| Dialer → TURN | Allocate and refresh relayed addresses |
| TURN → paired node | Forward wrapped packets to the peer |
| Peer → host application | Group allocations by session, authenticate and deliver payload |

The [Xray example](../xray/turnrelay_test.go) uses an authenticated mux
peer. The [Docker fixture](../test/integration/README.md) uses a compatible
WireGuard-fronted server. Section 10 describes the optional exit protocol.

## 2. Credential source

Use one authorized relay with static long-term credentials or supply a
`provider.Fetcher` callback. Source IDs are opaque to the transport.
The callback returns credentials and relay addresses. The credential pool
coordinates new leases, rate limits and allocation quotas. The root Dialer
can reuse a credential for new leases for up to 7 h 30 min after fetching.
This cutoff does not rotate active sessions. For shorter provider lifetimes,
[close and reopen the session](api-v1.md#credential-lifetime-and-renewal)
before expiry. Provider login belongs to the host.

## 3. Relay (`relay`)

One allocation per worker, made with pion/turn v5:

- The client uses connected UDP by default. Core requests 640 KiB socket
  buffers for a concrete `*net.UDPConn`. TCP and TLS over TCP use STUN
  framing (`turn.NewSTUNConn`). The dial hook supplies a raw connected
  socket. For TLS the client verifies the relay certificate before sending
  TURN messages. A blocked TCP segment can hold up later datagrams on the
  same connection. The relay-to-peer leg remains UDP in all three cases.
  See [transport selection](api-v1.md#turn-transport-and-failover-unreleased).
- `Allocate` with long-term credentials (username and password from the
  provider) and `REQUESTED-ADDRESS-FAMILY` IPv4, or IPv6 when the VPS
  address is IPv6. The reply's relayed address is what the VPS sees as the
  source of the tunnel.
- The first write towards the VPS makes pion/turn send `CreatePermission`
  for the VPS address, then `ChannelBind`. Until the binding is confirmed
  data goes as `Send` indications; afterwards every datagram is one
  ChannelData frame (4-byte header: channel number, length).
- pion/turn refreshes the allocation at half its lifetime, the permission
  every 120 s and the channel binding every 5 minutes.
- Keepalive: the worker sends a STUN `Binding` request to the relay every
  10 s for the lifetime of the allocation.
- Error classification on Allocate: a typed TURN error 486 is a quota error;
  401, 438 (stale nonce) and a typed 400 are auth errors; anything else is a
  transport error. A worker tries the next configured route and backs off
  after a failed cycle. Replacing an allocation preserves the mux session ID.

## 4. Obfuscation modes (`obfs`)

All three modes run a DTLS 1.2 client (pion/dtls v3) over the relayed
PacketConn with the same parameters, which is the set the whole server
family accepts:

| Parameter | Value |
|---|---|
| certificate | fresh self-signed ECDSA certificate per connection |
| peer verification | none by default; optional certificate-fingerprint pinning (`server_fingerprint`) |
| cipher suite | `TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256` only |
| extended master secret | required (RFC 7627) |
| connection id | extension offered (client sends the server's CID, requests none) |
| handshake timeout | 20 s (then the worker restarts) |

### 4.1 `srtp` (default)

Real DTLS-SRTP (RFC 5764). The handshake additionally carries the `use_srtp`
extension with the single profile `SRTP_AES128_CM_HMAC_SHA1_80`. After the
handshake the SRTP master keys and salts are exported from the DTLS session
(`EXTRACTOR-dtls_srtp` exporter, RFC 5764 section 4.2; pion/srtp
`ExtractSessionKeysFromDTLS`); the client encrypts with the client key and
decrypts with the server key. The DTLS connection stays open but carries no
application data after the handshake.

Every `Write` becomes one SRTP packet:

| Offset | Size | Field | Value |
|---|---|---|---|
| 0 | 1 | V, P, X, CC | `0x80` (version 2, no padding, no extension, no CSRC) |
| 1 | 1 | M, PT | `0x64` (marker 0, payload type 100) |
| 2 | 2 | sequence number | random initial value (RFC 3550), +1 per packet, big-endian |
| 4 | 4 | timestamp | random initial value (RFC 3550), + payload length per packet |
| 8 | 4 | SSRC | random, fixed for the connection |
| 12 | n | payload | the datagram (WireGuard packet or control frame), AES-128-CM encrypted |
| 12+n | 10 | authentication tag | HMAC-SHA1, 80 bits, over header and payload |

Wire size is payload + 22 bytes. `Read` demultiplexes the relayed
PacketConn by the first byte: 20..63 is a DTLS record (content types
change_cipher_spec, alert, handshake, application_data) and goes to the DTLS
state machine; 128..191 (RTP version 2) goes to SRTP unprotect; anything
else is dropped. Packets that fail authentication are dropped silently.

What the relay sees: a DTLS-SRTP handshake followed by RTP with payload
type 100, which is what a WebRTC media stream looks like.

### 4.2 `wrap` (WDTT-WRAP-v1)

Designed to be wire compatible with amurcanov/proxy-turn-vk-android and the
WDTT server family (ported from `android-client/obfs.go`); not yet verified
against a WDTT server, only against the in-process counterpart in
`obfs/obfstest`. The envelope is applied to every datagram of the relayed PacketConn,
including the DTLS handshake; inside it runs the plain DTLS session of
section 4.3 and the payload is the DTLS record. The relay only ever sees
RTP-looking packets.

Key: 32 bytes, either given raw (`WrapKey`) or derived
from a shared password:

```
key = HKDF-SHA256(IKM = password, salt = "WDTT-WRAP-v1",
                  info = "rtp-obfs/chacha20poly1305", length = 32)
```

Packet layout (`n` is the plaintext length, `r` the random padding length):

| Offset | Size | Field | Value |
|---|---|---|---|
| 0 | 1 | V, P, X, CC | `0xa0` (version 2, padding bit set, no extension, no CSRC) |
| 1 | 1 | M, PT | `0x6f` (payload type 111, Opus) by default; `0x60` (96) in video mode |
| 2 | 2 | sequence number | `initSeq + k` for the k-th packet of this sender, big-endian |
| 4 | 4 | timestamp | `initTS + 960*k + (k >> 16)` |
| 8 | 4 | SSRC | random, fixed for the sender |
| 12 | n + 16 | ChaCha20-Poly1305 ciphertext and 16-byte tag | AAD = the 12 header bytes |
| 28 + n | r | random padding | `r` random in 0..23 (audio) or 0..59 (video) |
| 28 + n + r | 1 | padding length | `r + 1` (1..24 or 1..60), as RTP padding requires |

`initSeq`, `initTS` and the SSRC are random per sender; `k` is a 64-bit
packet counter. 960 is 20 ms of 48 kHz Opus, so the timestamp advances like
an audio stream.

Nonce (12 bytes, derived from the header, so the receiver needs only the key):

| Offset | Size | Value |
|---|---|---|
| 0 | 4 | SSRC |
| 4 | 2 | sequence number |
| 6 | 2 | `00 00` |
| 8 | 4 | timestamp |

Receive path: a packet must be at least 29 bytes, RTP version 2 and payload
type 111 or 96, otherwise it is ignored; with the padding bit set the last
byte gives the padding length (rejected if 0 or larger than the packet);
the remainder is opened with the nonce above. Authentication failures are
dropped: during the handshake DTLS retransmits, afterwards it is one lost
datagram. A wrong password therefore shows up as a DTLS handshake timeout
(`obfs: dtls handshake: ...` after 20 s); the library cannot tell it apart
from a silent server.

Use a matching WRAP-v1 implementation on both endpoints. Keep the
underlying peer verification enabled. See [security](../SECURITY.md).

### 4.3 `dtls` (legacy, deprecated)

Plain DTLS 1.2 with the parameters of the table above and no envelope; this
is what cacggghp/vk-turn-proxy speaks. Each `Write` is one DTLS
application_data record, so the relay sees DTLS content types (20..23) in
the first byte. This mode is retained for compatibility.

## 5. Control plane (`mux/control.go`)

Three control frame types travel inside the obfuscation layer, in the same position as a
WireGuard datagram. Formats follow anton48/vk-turn-proxy (`server/group.go`
and the probe echo in `server/main.go`).

Hello, 20 bytes:

| Offset | Size | Value |
|---|---|---|
| 0 | 4 | `ff 47 52 50` (`0xff`, `G`, `R`, `P`) |
| 4 | 16 | session UUID, random per Dialer, identical on all N workers |

Probe, 12 bytes:

| Offset | Size | Value |
|---|---|---|
| 0 | 4 | `ff 50 4e 47` (`0xff`, `P`, `N`, `G`) |
| 4 | 8 | sequence number, big-endian, per worker, starts at 1 |

Auth, 20 bytes, sent only when a `password` is configured (the proxy-exit
server of section 10; a WireGuard-fronted server never expects it):

| Offset | Size | Value |
|---|---|---|
| 0 | 4 | `ff 41 55 54` (`0xff`, `A`, `U`, `T`) |
| 4 | 16 | `HMAC-SHA256(password, session UUID)`, truncated to 16 bytes |

Workers send a hello before declaring readiness and again every 30 seconds.
With a configured password, the first hello is followed by auth. Workers
send health probes every second. The server echoes probes and consumes
control messages. A worker restarts after 120 seconds without incoming data.

## 6. Multiplexing (`mux`)

- N workers (default 1, maximum 60), started 100 ms apart. A worker
  acquires a credential slot, allocates, runs the obfuscation handshake (at
  most 3 handshakes in flight), sends the initial frames and joins the pool.
- Workers share an uplink queue with 256 slots by default. Busy workers
  take fewer packets. A full queue blocks new writes until space is available,
  the deadline expires or the connection closes. Closing the connection or
  Dialer releases a blocked writer with `net.ErrClosed`.
- If a worker stops before sending or its first write fails, it tries to
  return the datagram to a separate shared retry queue. Workers never block
  on this return. The queue holds one slot per worker. A full retry queue
  or a second write failure drops the datagram.
- Downlink packets from all workers share a queue with 2048 entries. Only one
  active Dialer view may consume that queue.
- Multiple paths can reorder packets. The optional exit adds per-flow
  sequencing. Its timer behavior is described in section 10.
- The server closes an authenticated allocation after 90 seconds without
  reading a frame by default. Probes count as activity. Prolonged backpressure
  can also trigger this timeout. Once all allocations have left, the server
  retains the session for a separate grace period of 120 seconds by default.

## 7. Failure handling

| Condition | Behaviour |
|---|---|
| Fetch failure | Backoff and retry |
| Provider rate limit | Pause refresh and use available slots |
| TURN 486 | Mark a slot saturated |
| TURN 401 or stale nonce | Invalidate credentials and refresh |
| Handshake timeout | Restart worker with backoff |
| Full uplink queue | Wait until there is capacity, the write deadline expires or the session closes |
| Worker payload write failure | Restart the worker and retry the datagram at most once. The shared retry queue holds one slot per worker. A full retry queue or a second write failure drops the datagram. |
| No active workers | Queued writes can still succeed. Use `WaitReady` and an application-level reply to test reachability. |

Worker backoff: 2 s after the first failure, doubling to a cap of 60 s, with
jitter (a delay `d` sleeps between `d/2` and `3d/2`). The ladder resets to
2 s after any session that reached the active state or outlived 60 s, so a
single outage does not tax every later reconnect with the maximum wait.

## 8. Security notes

The session password authenticates a session to the paired server.
Pin the peer certificate to authenticate the server. An unpinned channel
requires independent peer verification. See the [security model](../SECURITY.md).

## 9. Compatibility

The [Docker lab](../test/integration/README.md) uses the internal Go host
with static coturn credentials, the pinned anton48 server and WireGuard.
The local test suite exercises SRTP, WRAP and DTLS with in-process peers.
Only the [engine matrix](../README.md#engine-support) describes Xray and
sing-box support.

## 10. Proxy-exit mode (`server_type: exit`)

The optional [exit library](../exit/listen.go) terminates the paired
transport. It dials the requested destinations under the host's policy.
This protocol is separate from the fixed-peer Xray outbound.

**Inner framing.** In exit mode every payload datagram on the pipe starts
with a one-byte discriminator. Control frames keep their `0xff` prefix
(section 5), so payload can never be mistaken for one.

| First byte | Meaning | Body |
|---|---|---|
| `0x00` | KCP side | loss sequence (u32), then one FEC shard |
| `0x01` | UDP side | one FEC shard |
| `0xff` | control frame | hello / probe / auth (section 5) |

**Block framing.** Multi-byte fields here are big-endian. Both data paths
use the [block codec](../exit/fecblock.go). The shard header contains a
block ID (u32), shard index (u8), data count (u8) and parity count (u8).
Data shards contain an original length (u16), payload and zero padding.
Parity covers these length-prefixed shards. A zero parity count still uses
the same framing. Each path batches up to ten payloads per block, with
separate flush intervals and adaptive parity based on KCP-side loss.

**TCP.** Each decoded payload on the KCP side is a KCP packet. The outer
loss sequence is stripped by [Demux](../exit/demux.go) before block decoding.
KCP's built-in FEC is disabled. The current [KCP tuning](../exit/kcp.go)
uses MTU 1187. A smux stream starts with `[0x01 CONNECT][atyp][addr][port]`
and then carries the TCP byte stream.

**UDP.** The decoded payload is
`[flow sequence u32][association u16][atyp][addr][port u16][payload]`.
Addresses on both paths use the SOCKS5 representation. A client binds one
association ID per packet socket. The server uses one UDP socket per session
and association. Replies carry the source address. The sequence drives
[per-flow reordering](../exit/reorder.go) after block decoding. A 6 ms timer checks the 12 ms gap
threshold even when no further packets arrive. A busy receiver can delay
the timer. The receiver tracks at most 4096 flows with 128 pending packets
per flow. A full sender table preserves active sequences and refuses new flows until idle cleanup. Payload limits
after framing are listed in the [migration guide](migration.md#packet-contract).

Use matching client and server revisions. The UDP sequence prefix was
introduced in v0.6.0-beta. Older layouts are not negotiated.

**Authentication.** Exit mode requires a `password`. Each worker sends the
`auth` frame (section 5) right after its hello; the server verifies
`HMAC-SHA256(password, session UUID)` before it lets the allocation join the
session. One check per allocation suffices: the session UUID travels only
inside DTLS/SRTP and is 128 random bits, so an allocation cannot join another
session without the password. Without auth a server that dials arbitrary
destinations would be an open proxy.

**Server behaviour.** The exit host uses the mux session ID plus the
association ID for UDP sockets. A KCP reconnect replaces its FEC reader and
keeps active UDP associations. Sockets are released after idle expiry,
session expiry or shutdown. The default destination policy rejects private,
loopback, link-local, multicast and unspecified addresses. Apply the host's
network access policy as well.
