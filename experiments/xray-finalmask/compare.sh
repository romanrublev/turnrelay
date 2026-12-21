#!/bin/sh
# TRIALS=30 ./compare.sh > results.jsonl
set -eu
unset COMPARISON_ARM
cd "$(dirname "$0")"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cp go.mod go.sum ./*.go testdata/*_test.go "$tmp/"
cd "$tmp"
export GOWORK=off
# XTLS/Xray-core#7532. Pin the module content as well as the git commit.
fork=github.com/n-yarvex/Xray-core
version=v1.260327.1-0.20261220221036-08c59e75ed22
sha=08c59e75ed2279549d6e5451899d45a15d4ab89f
go mod edit -replace="github.com/xtls/xray-core=$fork@$version"
cat >>go.sum <<EOF_SUM
$fork $version h1:s+uBqlELgOdZwC8QJheMy/ia3FXkca5RfUOQ73m/Vgo=
$fork $version/go.mod h1:dBSBOKvWmlqnvZKc9s+I+fbNO9STPtxfbmQf6+HF1cc=
EOF_SUM
go mod download -json "$fork@$version" > pin.json || { cat pin.json >&2; exit 1; }
grep -Fq "\"Hash\": \"$sha\"" pin.json || { echo "unverified PR commit" >&2; exit 1; }
go test -c -mod=mod -race="${RACE:-0}" -o compare .
./compare
