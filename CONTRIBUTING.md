# Contributing

[English](CONTRIBUTING.md) | [Русский](CONTRIBUTING.ru.md)


turnrelay is in beta and contributions are welcome.

## Ground rules

- **Scope.** This is a censorship-circumvention transport for research and
  personal use. Contributions should serve that; no account-farming,
  captcha-solving-as-a-service, or mass-targeting tooling.
- **Licensing.** The project is GPL-3.0. Only contribute code you can license
  under GPL-3.0. Do not paste code from PolyForm-Noncommercial or other
  incompatible sources; where you port from a GPL project, note it in a file
  header and in `NOTICE`.

## Development

The tray needs a C compiler and, on Ubuntu, `libayatana-appindicator3-dev`
and `pkg-config`.

```bash
make vet test build    # core and all three CLIs
make singbox           # adapter with the pinned sing-box
make check-app         # vet, race tests and build with release features
make check-tray        # vet, race tests and build for the menu
make check-latest      # external consumer with the latest stable sing-box
```

CI runs all four modules on Linux and macOS and repeats engine startup and
shutdown ten times under the race detector. The external check needs access
to the Go module proxy. It uses the local adapter and its published core
dependency, ignoring the nested module's local replacements.

- Tests run in-process against local stand-ins (a pion/turn server, obfs
  servers) and never touch VK. Keep it that way; a live-VK test belongs in a
  manual runbook, not `go test`.
- New behaviour comes with a test. Match the surrounding style.

## Reporting

- Bugs and protocol changes (VK evolves its API - breakage there is common):
  open an issue with the relevant log lines. Do not paste real call links,
  credentials, or server IPs.
