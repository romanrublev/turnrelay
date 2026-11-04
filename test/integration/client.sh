#!/usr/bin/env bash
# Client side of the interop test: bring up turnrelay-udp against coturn and
# the anton48 SRTP server, point a real WireGuard at it, fetch the web target
# through the tunnel and compare the body.
set -uo pipefail

LOG=/tmp/turnrelay-udp.log
WANT=ok-through-relay
export CONNS=${CONNS:-4} TURN=${TURN:-172.28.0.10:3478} SERVER=${SERVER:-172.28.0.20:56004}

turnrelay-udp >"$LOG" 2>&1 &
RELAY_PID=$!

fail() {
  echo "FAIL: $*" >&2
  echo "--- turnrelay-udp log ---" >&2
  cat "$LOG" >&2
  echo "--- wg show ---" >&2
  wg show >&2 || true
  kill "$RELAY_PID" 2>/dev/null
  exit 1
}

for i in $(seq 1 60); do
  if grep -q 'fixture ready' "$LOG"; then break; fi
  kill -0 "$RELAY_PID" 2>/dev/null || fail "fixture exited early"
  sleep 1
done
grep -q 'fixture ready' "$LOG" || fail "workers did not become ready"

wg-quick up /etc/wireguard/wg0.conf || fail "wg-quick up failed"

body=$(curl -s --max-time 15 http://172.28.0.40:5678 || true)
body=${body//$'\n'/}
echo "curl body: '$body'"
[ "$body" = "$WANT" ] || fail "body mismatch: got '$body', want '$WANT'"

echo "$WANT"
echo "--- wg show ---"
wg show
echo "--- turnrelay-udp log tail ---"
tail -n 12 "$LOG"
wg-quick down /etc/wireguard/wg0.conf >/dev/null 2>&1 || true
kill "$RELAY_PID" 2>/dev/null
exit 0
