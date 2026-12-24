# Security model

[Русский](SECURITY.ru.md)

Use only TURN infrastructure you are authorized to use. The relay observes
client and peer addresses, timing and traffic volume. The host owns access
policy, credentials, DNS, routes, resource budgets and endpoint identity.

- Verify a stable certificate fingerprint via a trusted channel. Supply its
  32 raw SHA-256 bytes as `ServerFingerprint`. An empty pin in the low-level
  API skips peer verification. Only use that mode if a higher layer verifies
  the peer. Keep certificate keys and credentials outside the repository.
- The paired mux authenticates sessions with a shared password. Anyone with
  the password can open a session. It does not authenticate the server.
  Configure a nonempty password and rotate both ends together.
- The optional exit terminates the transport and can observe plaintext
  application traffic. Keep end-to-end protections where required. The
  sing-box exit profile requires a password and a 64-digit hexadecimal pin.
  Keep `AllowPrivate` disabled and enforce your own outbound policy.
- For [dynamic providers](docs/providers.md), choose the HTTPS issuer and
  relay allowlist in trusted application code. Keep bearer tokens out of
  URLs. Restrict resolved destinations in the dialer. The ICE adapter
  expects the application to authorize the supplied URLs.
- Keep host-specific secrets out of callbacks, errors, traces and statistics.
  Limit concurrent sessions, workers and UDP associations in the host.
  Use deadlines. Close sockets and cancel contexts on shutdown.

See [migration](docs/migration.md) and [protocol](docs/protocol.md).
Report sensitive issues privately to the maintainer. Avoid public logs
containing credentials or identifying network information.
