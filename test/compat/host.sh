#!/usr/bin/env bash
# Compile and exercise the checkout as a dependency of a separate host.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export GOWORK=off
module=github.com/romanrublev/turnrelay
cp "$root/test/compat/testdata/host_test.go" "$tmp/"
cd "$tmp"
go mod init example.org/host
go mod edit -require="$module@v0.0.0" -replace="$module=$root"
go mod tidy
go test -mod=readonly -race -v -count=1 -timeout=45s .
