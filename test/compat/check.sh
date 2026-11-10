#!/usr/bin/env bash
# Keep compatibility experiments out of the three checked-in module graphs.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export GOWORK=off
module=github.com/romanrublev/turnrelay
cd "$tmp"
case "${1:-}" in
  xray-main)
    cp -R "$root/xray/." .
    git apply compat/900fb489636b.patch
    go mod edit -replace="$module=$root" \
      -require=github.com/xtls/xray-core@v1.260327.1-0.20261221023941-900fb489636b
    go mod tidy
    go list -m github.com/xtls/xray-core
    go vet ./...
    go test -race -count=1 ./...
    ;;
  mihomo)
    go mod init example.org/host
    go mod edit -replace="$module=$root" -require="$module@v0.0.0" \
      -require=github.com/metacubex/mihomo@v1.19.35
    cat > main.go <<'GO'
package main
import (
 _ "github.com/romanrublev/turnrelay"
 _ "github.com/romanrublev/turnrelay/exit"
 _ "github.com/metacubex/mihomo/adapter/outbound"
)
func main() {}
GO
    go mod tidy
    go list -m github.com/metacubex/mihomo
    go build .
    ;;
  latest-sing-box)
    go mod init example.org/host
    go mod edit -replace="$module=$root" -replace="$module/singbox=$root/singbox"
    go get -t "$module/singbox@v0.0.0" github.com/sagernet/sing-box@latest
    go list -m github.com/sagernet/sing-box
    go test -race -count=1 "$module/singbox"
    ;;
  *) echo 'expected xray-main, latest-sing-box or mihomo' >&2; exit 2 ;;
esac
