# TurnRelay Core v1.1.0 · 22 December 2026

[Русский](release-notes-v1.1.ru.md) · [Go API](api-v1.md#turn-transport-and-failover) · [Compatibility](compatibility.md)

A Go host can now use verified TLS to reach a TURN server and supply
an ordered list of backup servers. A session keeps its packet socket
and logical peer across allocation changes. Packets may still be lost
or reordered during a switch.

## Install

Use Go 1.27 or later. Select only the modules your application embeds.

```sh
go get github.com/romanrublev/turnrelay@v1.1.0
# Optional external adapters
go get github.com/romanrublev/turnrelay/xray@v0.1.2
go get github.com/romanrublev/turnrelay/singbox@v1.0.2
```

The adapter patches update their Core dependency. The Xray outbound remains
experimental. Both require registration in Go. These patches add no new
stock JSON configuration or client binaries.

## Upgrade a session

Existing configurations default to UDP and keep support for `TURNUDP`.
When setting `TURNTransport`, leave `TURNUDP` unset. To use two authorized
TLS relays with an existing static configuration, set the following fields
before calling `New` or `OpenPacket`.

```go
cfg.TURNServer = "turn.example.org:5349"
cfg.TURNTransport = turnrelay.TransportTLS
cfg.TURNFallbacks = []turnrelay.TURNEndpoint{{
    Server: "backup.example.org:5349", Transport: turnrelay.TransportTLS,
    Username: backupUser, Password: backupPassword,
}}
```

- TLS verifies the TURN server. Keep the paired node's certificate pin and
  session password configured separately. The relay-to-peer leg stays UDP.
- Each worker advances on failed setup, lost allocation or `Handover`.
  Mixing TLS with UDP or TCP requires `AllowInsecureFallback`, including
  when cycling back to the primary. Keep every route on TLS to prevent
  a plaintext fallback after a certificate error.
- With backups, the default timeout is five seconds for each TURN setup
  and another five for the exit handshake. Adjust `TURNConnectTimeout`
  for slow paths. Canceling setup interrupts blocked socket writes.

## Xray experiment

The separate [FinalMask lab](../experiments/xray-finalmask/TRANSPORTS.md)
kept one mKCP stream alive across 15 of 15 local TURN restarts in three
trials, including UDP → TCP → TLS. The tests used a cooperating exit.
These results cover loopback. WAN reliability and a 24-hour soak on
v1.1.0 remain unverified. The experiment is separate from the released
outbound and stock Xray-core.
