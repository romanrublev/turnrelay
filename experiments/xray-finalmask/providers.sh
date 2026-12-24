#!/bin/sh
# Stage the lab against this checkout without changing its published Core pin.
set -eu
cd "$(dirname "$0")"
core=$(cd ../.. && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cp go.mod go.sum ./*.go "$tmp/"
for file in testdata/providers/*_test.go; do
    cp "$file" "$tmp/dynamic_${file##*/}"
done
cd "$tmp"
export GOWORK=off
go mod edit -replace="github.com/romanrublev/turnrelay=$core"
trials=${TRIALS:-1}
case "$trials" in
    0*|*[!0-9]*|????*) echo "TRIALS must be in 1..999" >&2; exit 2 ;;
esac
go vet -mod=readonly .
go test -mod=readonly -race -v -count="$trials" -timeout="$((60 * trials))s" -run '^Test(MKCP(DynamicProviders|SharedIssuer)|WANDynamicLoopback)$' .
