#!/bin/sh
# TRIALS=3 RACE=1 make xray-transports > measurements.jsonl
set -eu
trials=${TRIALS:-3}
case "$trials" in
    0*|*[!0-9]*|??????*) echo "TRIALS must be in 1..99999" >&2; exit 2 ;;
esac
cd "$(dirname "$0")"
core=$(cd ../.. && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cp go.mod go.sum mask.go recovery.go path.go handover_test.go testdata/transports/*_test.go "$tmp/"
cd "$tmp"
export GOWORK=off
go mod edit -replace="github.com/romanrublev/turnrelay=$core"
go test -c -mod=readonly -race="${RACE:-0}" -o transports .
i=1
while [ "$i" -le "$trials" ]; do
    # Keep test logs separate from the JSON lines on fd 3.
    TRIAL=$i ./transports -test.run='^TestTransports$' -test.timeout=2m 3>&1 >&2
    i=$((i + 1))
done
