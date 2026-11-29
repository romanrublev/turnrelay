#!/usr/bin/env bash
# The coturn fixture is isolated from other hosts, even on the local network.
set -euo pipefail
cd "$(dirname "$0")/../.."
TURNRELAY_LAB=pion go test -race -v -count=1 -run '^TestImpairedPath$' .
tmp=$(mktemp -d)
relay=
cleanup() {
  if [[ -n "$relay" ]]; then docker rm -f "$relay" >/dev/null || true; fi
  rm -rf -- "$tmp"
}
trap cleanup EXIT
case "$(docker info --format '{{.Architecture}}')" in
  aarch64|arm64) arch=arm64 ;;
  x86_64|amd64) arch=amd64 ;;
  *) echo 'test requires Docker on arm64 or amd64' >&2; exit 1 ;;
esac
GOOS=linux GOARCH=$arch CGO_ENABLED=0 go test -c -o "$tmp/lab.test" .
chmod 755 "$tmp"
relay=$(docker run --rm -d --network none coturn/coturn:4.6 \
  -n --no-cli --no-tls --no-dtls --allow-loopback-peers \
  --listening-ip=127.0.0.1 --relay-ip=127.0.0.1 --realm=turnrelay.test \
  --lt-cred-mech --user=user:pass --log-file=stdout)
docker run --rm --network "container:$relay" -v "$tmp:/suite:ro" \
  -e TURNRELAY_LAB=coturn --entrypoint /suite/lab.test coturn/coturn:4.6 \
  -test.timeout=45s -test.v -test.run '^TestImpairedPath$'
