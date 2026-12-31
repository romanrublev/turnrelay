#!/usr/bin/env bash
# Keep compatibility experiments out of the checked-in module graphs.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export GOWORK=off
module=github.com/romanrublev/turnrelay
cd "$tmp"
xray=github.com/xtls/xray-core
check_xray() (
    local src=$1 version=$2
    mkdir "$tmp/$src"
    cd "$tmp/$src"
    if [[ $src == xray ]]; then
        cp -R "$root/xray/." .
        cp "$root/test/compat/testdata/xray_renewal_test.go" .
        go mod edit -replace="$module=$root"
    else
        cp -R "$root/experiments/xray-finalmask/." .
    fi
    go mod edit -require="$xray@$version"
    go mod tidy
    go list -m "$xray"
    [[ $(go list -m -f '{{.Version}}' "$xray") == "$version" ]] || {
        echo "Go selected another Xray version, expected $version" >&2
        exit 1
    }
    go vet ./...
    go test -race -count=1 -timeout=90s ./...
)

case "${1:-}" in
  xray-providers)
    version=$(cd "$root/xray" && go list -mod=readonly -m -f '{{.Version}}' "$xray")
    check_xray xray "$version"
    ;;
  xray-main)
    # First main revision with the single-outbound session API (XTLS/Xray-core#7830).
    check_xray xray v1.260327.1-0.20261230043931-dac0d69edc43
    ;;
  xray-tip)
    # Resolve once so both tests use the same commit even if main advances.
    sha=$(git ls-remote --exit-code https://github.com/XTLS/Xray-core.git refs/heads/main | cut -f1)
    [[ $sha =~ ^[0-9a-f]{40}$ ]]
    echo "Xray-core main at $sha"
    version=$(go list -m -f '{{.Version}}' "$xray@$sha")
    check_xray xray "$version"
    check_xray finalmask "$version"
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
  *) echo 'expected xray-providers, xray-main, xray-tip, latest-sing-box or mihomo' >&2; exit 2 ;;
esac
