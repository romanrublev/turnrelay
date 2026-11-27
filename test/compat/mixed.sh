#!/usr/bin/env bash
# Build the same test host twice, with each revision's own Go module graph.
set -euo pipefail
cd "$(dirname "$0")/../.."
root=$PWD
legacy=06f8b98f8648852f3638b12067bc6e95a06444ac # v0.7.0-beta
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export GOWORK=off
mkdir "$tmp/old"
git archive "$legacy" | tar -xf - -C "$tmp/old"
build() {
  (cd "$1" && go test -mod=readonly -race -c -o "$tmp/$2" "$root/test/compat/testdata/mixed_test.go")
}
build "$tmp/old" old.test
build "$root" new.test
for pair in 'old new' 'new old'; do
  read -r client server <<< "$pair"
  echo "client=$client server=$server"
  MIXED_PEER="$tmp/$server.test" "$tmp/$client.test" -test.run '^TestMixedClient$' -test.v -test.timeout=35s
done
